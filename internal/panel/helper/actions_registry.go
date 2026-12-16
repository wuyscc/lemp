package helper

import (
	"context"
	"encoding/json"
	"time"

	"meow/internal/core/hostsecurity"
	"meow/internal/panel/helper/rpc"
)

// actionDecl is one helper action: its handler and the policy Handle and
// serveConn apply around it (docs/adr/0001-locking.md). Every rpc.Action*
// constant has exactly one declaration in Server.declare; nothing else keys
// policy by action name.
type actionDecl struct {
	run func(context.Context, json.RawMessage) (any, error)
	// site states whether Handle takes the site lock in the request's
	// domain before s.mu, or why it does not. It has no default.
	site siteDecision
	// mutex is how the action runs against s.mu; the zero value holds it.
	mutex mutexPolicy
	// timeout is the request's deadline; the zero value is cfg.Timeout.
	timeout timeoutPolicy
}

// siteDecision is takesSiteLock or the reason an action takes no site lock
// in Handle. The code below Handle re-enters a site lock through the ctx.
type siteDecision string

// takesSiteLock: the action changes one site's serving or account state, so
// Handle takes that site's lifecycle lock before s.mu.
const takesSiteLock siteDecision = "site lock in Handle"

// Reasons shared by several actions for taking no site lock in Handle.
const (
	readOnly   siteDecision = "reads only"
	hostWide   siteDecision = "changes host-wide config, no one site; transactions take the config lock"
	dbAccount  siteDecision = "changes database server objects, not a site; dbuser.set_password takes the site DB lock in the db module"
	siteFiles  siteDecision = "edits site files as the site user, not its serving or account state"
	startsJob  siteDecision = "starts or reads a background job, which takes its own locks with the job waits"
	backupHost siteDecision = "backup archives and remotes, not a site's serving state"
)

// mutexPolicy is how an action runs against s.mu.
type mutexPolicy int

const (
	// holdsMutex: actions run one at a time under s.mu, after any site lock.
	holdsMutex mutexPolicy = iota
	// longRunning: backups run for minutes and are single-flight
	// (backupRunning); they take s.mu only briefly where they touch shared
	// state.
	longRunning
	// networkOnly: the action does not mutate local stack configuration, so
	// it skips s.mu (a slow remote must not stall other actions).
	networkOnly
)

// timeoutPolicy picks a request's deadline.
type timeoutPolicy int

const (
	// The zero value is cfg.Timeout, the default request budget.
	_ timeoutPolicy = iota
	// acmeTimeout is cfg.ACMETimeout for the certbot run plus cfg.Timeout
	// for the rest.
	acmeTimeout
	// backupTimeout is cfg.BackupTimeout, the bound on one backup.
	backupTimeout
	// packageCheckTimeout bounds a repository metadata refresh.
	packageCheckTimeout
	// dbRestartTimeout bounds a database server restart and, when the
	// server does not take the change, the rollback restart.
	dbRestartTimeout
	siteCreationTimeout
)

// timeout bounds one request by its action's declaration; an unknown action
// gets cfg.Timeout and is answered "unknown action" by Handle.
func (s *Server) timeout(action string) time.Duration {
	switch s.actions[action].timeout {
	case acmeTimeout:
		return s.cfg.ACMETimeout + s.cfg.Timeout
	case backupTimeout:
		return s.cfg.BackupTimeout
	case packageCheckTimeout:
		return 4 * time.Minute
	case dbRestartTimeout:
		return DBRestartTimeout
	case siteCreationTimeout:
		return min(3*s.cfg.Timeout, 165*time.Second)
	default:
		return s.cfg.Timeout
	}
}

// DBRestartTimeout is db.network_set's deadline; the panel waits longer.
const DBRestartTimeout = 150 * time.Second

// declare returns the helper's actions, keyed by wire name.
func (s *Server) declare() map[string]actionDecl {
	return map[string]actionDecl{
		rpc.ActionSvcObserve:      {run: s.svcObserve, site: readOnly, mutex: networkOnly},
		rpc.ActionSvcList:         {run: s.svcList, site: readOnly, mutex: networkOnly},
		rpc.ActionSvcControl:      {run: s.svcControl, site: "takes the config lock for reload/restart of a config unit"},
		rpc.ActionSvcTest:         {run: s.svcTest, site: "takes the config lock"},
		rpc.ActionNginxTestReload: {run: s.nginxTestReload, site: "takes the config lock"},
		rpc.ActionFSWriteAtomic:   {run: s.writeAtomic, site: hostWide},

		rpc.ActionNginxWriteVhost:  {run: s.writeVhost, site: takesSiteLock},
		rpc.ActionNginxDeleteVhost: {run: s.deleteVhost, site: takesSiteLock},
		rpc.ActionNginxFileList:    {run: s.nginxFileList, site: readOnly},
		rpc.ActionNginxFileRead:    {run: s.nginxFileRead, site: readOnly},
		rpc.ActionNginxFileTest:    {run: s.nginxFileTest, site: "tests a candidate file without saving it"},
		rpc.ActionNginxFileSave:    {run: s.nginxFileSave, site: "edits one nginx file in a transaction; no site lock (ADR 0001 follow-up d)"},

		rpc.ActionNginxSnippetList:    {run: s.nginxSnippetList, site: readOnly},
		rpc.ActionNginxSnippetPreview: {run: s.nginxSnippetPreview, site: readOnly},
		rpc.ActionNginxSnippetApply:   {run: s.nginxSnippetApply, site: takesSiteLock},
		rpc.ActionNginxSnippetRemove:  {run: s.nginxSnippetRemove, site: takesSiteLock},
		rpc.ActionSiteCreate:          {run: s.siteCreate, site: takesSiteLock},
		rpc.ActionSitePrepareCreation: {run: s.sitePrepareCreation, site: takesSiteLock, timeout: siteCreationTimeout},
		rpc.ActionSiteDatabase:        {run: s.siteDatabase, site: takesSiteLock},
		rpc.ActionSiteIdentity:        {run: s.siteIdentity, site: readOnly},
		// The vhost a site.www read parses is replaced atomically.
		rpc.ActionSiteWWW: {run: s.siteWWW, site: readOnly, mutex: networkOnly},
		// site.linked_database reads the site registry, the credentials store
		// and the ownership ledger, each of which is written atomically.
		rpc.ActionSiteLinkedDatabase: {run: s.siteLinkedDatabase, site: readOnly, mutex: networkOnly},
		rpc.ActionTimezoneGet:        {run: s.timezoneGet, site: readOnly},
		rpc.ActionTimezoneSet:        {run: s.timezoneSet, site: "changes the host timezone, no one site; its delayed nginx restart unit takes the config lock itself"},
		rpc.ActionACMEEmailGet:       {run: s.acmeEmailGet, site: readOnly},
		rpc.ActionACMEEmailSet:       {run: s.acmeEmailSet, site: "updates acme_email in the host state file under the state lock, no one site"},
		rpc.ActionSystemSelfUpdate:   {run: s.systemSelfUpdate, site: "starts a detached meow update transient unit; the CLI takes the install lock itself and restarts panel units"},
		rpc.ActionSiteRemove:         {run: s.siteRemove, site: takesSiteLock},
		rpc.ActionSiteServing:        {run: s.applySiteServing, site: takesSiteLock},
		rpc.ActionSiteScan:           {run: s.siteScan, site: readOnly},
		rpc.ActionPHPWritePool:       {run: s.writePool, site: takesSiteLock},
		rpc.ActionPHPDeletePool:      {run: s.deletePool, site: takesSiteLock},
		rpc.ActionPHPWriteIni:        {run: s.writeIni, site: hostWide},
		rpc.ActionPHPExtList:         {run: s.phpExtList, site: readOnly},
		rpc.ActionPHPPackages:        {run: s.phpPackages, site: readOnly, mutex: networkOnly},
		rpc.ActionPackageStatus:      {run: s.packageStatus, site: readOnly, mutex: networkOnly},
		rpc.ActionPackageCheck:       {run: s.packageCheck, site: readOnly, mutex: networkOnly, timeout: packageCheckTimeout},
		rpc.ActionPackageSystem:      {run: s.packageSystem, site: readOnly, mutex: networkOnly},
		rpc.ActionPackageSystemCheck: {run: s.packageSystemCheck, site: "refreshes repository metadata and the package cache leaf lock; changes no site", mutex: networkOnly, timeout: packageCheckTimeout},
		rpc.ActionPackageUpgrade:     {run: s.packageUpgrade, site: "starts a host-wide job that takes the install lock fail fast, then the config lock only for the nginx/PHP-FPM reloads; no one site"},
		rpc.ActionPHPExtAdd:          {run: s.phpExtAdd, site: startsJob},
		rpc.ActionPHPExtRemove:       {run: s.phpExtRemove, site: startsJob},
		rpc.ActionPHPLegacy:          {run: s.phpLegacy, site: readOnly, mutex: networkOnly},
		rpc.ActionPHPList:            {run: s.phpList, site: readOnly},
		rpc.ActionPHPInstall:         {run: s.phpInstall, site: startsJob},
		rpc.ActionPHPRemove:          {run: s.phpRemove, site: startsJob},
		rpc.ActionPHPDefault:         {run: s.phpDefault, site: hostWide},

		rpc.ActionDBCreate:          {run: s.dbCreate, site: dbAccount},
		rpc.ActionDBDrop:            {run: s.dbDrop, site: dbAccount},
		rpc.ActionDBUserCreate:      {run: s.dbUserCreate, site: dbAccount},
		rpc.ActionDBUserSetPassword: {run: s.dbUserSetPassword, site: dbAccount},
		rpc.ActionDBUserDrop:        {run: s.dbUserDrop, site: dbAccount},
		rpc.ActionDBGrantSet:        {run: s.dbGrantSet, site: dbAccount},
		rpc.ActionDBGrantRevoke:     {run: s.dbGrantRevoke, site: dbAccount},
		rpc.ActionDBList:            {run: s.dbList, site: readOnly},
		rpc.ActionDBAdopt:           {run: s.dbAdopt, site: dbAccount},
		rpc.ActionDBNetworkGet:      {run: s.dbNetworkGet, site: readOnly},
		// Restarting the database server can take a while, twice when the
		// change is rolled back; like tune's database restart it runs under
		// the configuration lock, which ApplyNetwork takes.
		rpc.ActionDBNetworkSet: {run: s.dbNetworkSet, site: "changes the database server's host-wide network config, no one site; ApplyNetwork takes the config lock around the write and restart", timeout: dbRestartTimeout},
		rpc.ActionDBLoggingGet: {run: s.dbLoggingGet, site: readOnly},
		rpc.ActionDBLoggingSet: {run: s.dbLoggingSet, site: "changes host-wide logging under the configuration lock", timeout: dbRestartTimeout},

		rpc.ActionCertIssue:  {run: s.certIssue, site: takesSiteLock, timeout: acmeTimeout},
		rpc.ActionCertRenew:  {run: s.certRenew, site: takesSiteLock, timeout: acmeTimeout},
		rpc.ActionCertUpload: {run: s.certUpload, site: takesSiteLock},
		rpc.ActionCertRemove: {run: s.certRemove, site: takesSiteLock},
		// Public certificate metadata is read from atomically replaced files.
		rpc.ActionCertGet:  {run: s.certGet, site: readOnly, mutex: networkOnly},
		rpc.ActionCertList: {run: s.certList, site: readOnly},

		rpc.ActionLogList: {run: s.logList, site: readOnly},
		rpc.ActionLogTail: {run: s.logTail, site: readOnly},

		rpc.ActionFSList:   {run: s.fsList, site: readOnly},
		rpc.ActionFSRead:   {run: s.fsRead, site: readOnly},
		rpc.ActionFSWrite:  {run: s.fsWrite, site: siteFiles},
		rpc.ActionFSMkdir:  {run: s.fsMkdir, site: siteFiles},
		rpc.ActionFSDelete: {run: s.fsDelete, site: siteFiles},
		rpc.ActionFSRename: {run: s.fsRename, site: siteFiles},
		rpc.ActionFSUpload: {run: s.fsUpload, site: siteFiles},

		rpc.ActionCronWrite: {run: s.cronWrite, site: takesSiteLock},

		rpc.ActionBackupRun:     {run: s.backupRun, site: backupHost, mutex: longRunning, timeout: backupTimeout},
		rpc.ActionBackupList:    {run: s.backupList, site: readOnly},
		rpc.ActionBackupDelete:  {run: s.backupDelete, site: backupHost},
		rpc.ActionBackupRestore: {run: s.backupRestore, site: "long-running: takes the site lock itself after resolving the domain from the archive", mutex: longRunning, timeout: backupTimeout},

		rpc.ActionBackupPush:         {run: s.backupPush, site: backupHost, mutex: longRunning, timeout: backupTimeout},
		rpc.ActionBackupPull:         {run: s.backupPull, site: backupHost, mutex: longRunning, timeout: backupTimeout},
		rpc.ActionBackupRemoteList:   {run: s.backupRemoteList, site: readOnly, mutex: networkOnly},
		rpc.ActionBackupRemoteDelete: {run: s.backupRemoteDelete, site: backupHost, mutex: networkOnly},
		rpc.ActionBackupTargetTest:   {run: s.backupTargetTest, site: readOnly, mutex: networkOnly},

		rpc.ActionSecurityFail2ban: {run: s.fail2ban, site: readOnly},
		rpc.ActionFail2banChange:   {run: s.fail2banChange, site: hostWide},
		rpc.ActionSecurityFirewall: {run: s.firewall, site: readOnly},
		rpc.ActionSecuritySSH:      {run: hostSecRead(s, hostsecurity.Manager.SSH), site: readOnly},
		rpc.ActionSecuritySSHStage: {run: hostSecCall(s, hostsecurity.Manager.StageSSHArgs), site: hostWide},
		rpc.ActionSecurityNFT:      {run: hostSecRead(s, hostsecurity.Manager.NFT), site: readOnly},
		rpc.ActionSecurityNFTStage: {run: hostSecCall(s, hostsecurity.Manager.StageNFTArgs), site: hostWide},
		rpc.ActionSecurityFinish:   {run: hostSecCall(s, hostsecurity.Manager.FinishChange), site: hostWide},
		rpc.ActionSecurityProbes:   {run: hostSecRead(s, func(m hostsecurity.Manager, _ context.Context) (hostsecurity.Probes, error) { return m.Probes() }), site: readOnly},
		rpc.ActionSecurityProbesSet: {run: hostSecCall(s, func(m hostsecurity.Manager, ctx context.Context, args hostsecurity.Probes) (hostsecurity.Probes, error) {
			if err := m.SetProbes(ctx, args); err != nil {
				return hostsecurity.Probes{}, err
			}
			return m.Probes()
		}), site: hostWide},
		rpc.ActionProbeMonitor:       {run: hostSecCall(s, hostsecurity.Manager.ProbeMonitor), site: readOnly},
		rpc.ActionProbeMonitorSet:    {run: hostSecCall(s, hostsecurity.Manager.ConfigureProbeMonitor), site: hostWide},
		rpc.ActionProbeMonitorAction: {run: hostSecCall(s, hostsecurity.Manager.HandleProbeFinding), site: hostWide},
		rpc.ActionClamAV:             {run: hostSecRead(s, hostsecurity.Manager.ClamAV), site: readOnly, mutex: networkOnly},
		rpc.ActionClamAVConfigure: {run: hostSecCall(s, func(m hostsecurity.Manager, ctx context.Context, args hostsecurity.ClamAVConfig) (hostsecurity.ClamAVStatus, error) {
			if err := m.ConfigureClamAV(ctx, args); err != nil {
				return hostsecurity.ClamAVStatus{}, err
			}
			return m.ClamAV(ctx)
		}), site: hostWide, mutex: networkOnly},
		rpc.ActionClamAVInstall: {run: hostSecRun(s, hostsecurity.Manager.StartClamAVInstall), site: startsJob, mutex: networkOnly},
		rpc.ActionClamAVScan: {run: hostSecCall(s, func(m hostsecurity.Manager, ctx context.Context, args hostsecurity.ClamAVScanArgs) (rpc.ToolRunResult, error) {
			id, err := m.StartClamAVScan(ctx, args.Domain)
			return rpc.ToolRunResult{Job: id}, err
		}), site: startsJob, mutex: networkOnly},
		rpc.ActionClamAVUpdate: {run: hostSecRun(s, hostsecurity.Manager.StartClamAVUpdate), site: startsJob, mutex: networkOnly},
		rpc.ActionClamAVJob: {run: hostSecCall(s, func(m hostsecurity.Manager, ctx context.Context, args rpc.ToolStatusArgs) (rpc.ClamAVJobResult, error) {
			job, err := m.ClamAVConsoleJob(ctx, args.Job, args.Offset)
			if err != nil {
				return rpc.ClamAVJobResult{}, err
			}
			return clamAVJobResult(args.Job, job), nil
		}), site: readOnly, mutex: networkOnly},
		rpc.ActionClamAVReport: {run: hostSecCall(s, func(m hostsecurity.Manager, _ context.Context, args hostsecurity.ClamAVReportArgs) (hostsecurity.ClamAVFindingPage, error) {
			return m.ClamAVReportFindings(args.ID, args.Offset)
		}), site: readOnly, mutex: networkOnly},

		// tools.* keep their own state (toolState) and must answer while a job runs.
		rpc.ActionToolsRun:    {run: s.toolsRun, site: startsJob, mutex: networkOnly},
		rpc.ActionToolsStatus: {run: s.toolsStatus, site: readOnly, mutex: networkOnly},
		rpc.ActionToolsList:   {run: s.toolsList, site: readOnly, mutex: networkOnly},

		rpc.ActionSystemSelfUpdateStatus: {run: s.systemSelfUpdateStatus, site: readOnly, mutex: networkOnly},
	}
}
