package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"

	"meow/internal/core/packages"
	"meow/internal/core/stack/db"
)

// ErrUnavailable is returned by (*Client).Call when the client is nil.
var ErrUnavailable = errors.New("helper client is nil")

// Caller executes a helper RPC action. *Client implements Caller; tests may
// pass a fake Caller via NewClientWithCaller.
type Caller interface {
	Call(ctx context.Context, action string, args, out any) error
}

// Client calls the helper over its unix socket (or via caller in tests). Use
// ctx for timeouts.
type Client struct {
	Socket string
	caller Caller
}

// NewClientWithCaller returns a Client that delegates Call to c instead of
// dialing a unix socket (intended for tests).
func NewClientWithCaller(c Caller) *Client {
	return &Client{caller: c}
}

// Call runs action with args and decodes the result into out (if non-nil).
// Helper-side failures are returned as *Error.
func (c *Client) Call(ctx context.Context, action string, args, out any) error {
	if c == nil {
		return ErrUnavailable
	}
	if c.caller != nil {
		return c.caller.Call(ctx, action, args, out)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	if writeErr := json.NewEncoder(conn).Encode(Request{Action: action, Args: raw}); writeErr != nil {
		// The server may reject an unauthorized peer and close before reading.
		var resp Response
		if json.NewDecoder(io.LimitReader(conn, MaxRequestBytes)).Decode(&resp) == nil && resp.Error != nil {
			return resp.Error
		}
		return writeErr
	}
	var resp Response
	if err := json.NewDecoder(io.LimitReader(conn, MaxRequestBytes)).Decode(&resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}

func callResult[T any](ctx context.Context, c *Client, action string, args any) (T, error) {
	var out T
	err := c.Call(ctx, action, args, &out)
	return out, err
}

func (c *Client) SvcList(ctx context.Context) ([]Service, error) {
	return callResult[[]Service](ctx, c, ActionSvcList, struct{}{})
}

func (c *Client) SvcControl(ctx context.Context, args SvcControlArgs) (SvcControlResult, error) {
	return callResult[SvcControlResult](ctx, c, ActionSvcControl, args)
}

func (c *Client) SvcTest(ctx context.Context, unit string) (SvcTestResult, error) {
	return callResult[SvcTestResult](ctx, c, ActionSvcTest, SvcTestArgs{Unit: unit})
}

func (c *Client) CreateSite(ctx context.Context, a SiteCreateArgs) (SiteInfo, error) {
	return callResult[SiteInfo](ctx, c, ActionSiteCreate, a)
}

func (c *Client) PrepareSiteCreation(ctx context.Context, a SitePrepareCreationArgs) (SitePrepareCreationResult, error) {
	return callResult[SitePrepareCreationResult](ctx, c, ActionSitePrepareCreation, a)
}

func (c *Client) CreateSiteDatabase(ctx context.Context, args SiteDatabaseArgs) (db.Provisioned, error) {
	return callResult[db.Provisioned](ctx, c, ActionSiteDatabase, args)
}

func (c *Client) SiteIdentity(ctx context.Context, args SiteIdentityArgs) (string, error) {
	return callResult[string](ctx, c, ActionSiteIdentity, args)
}

// SiteWWW reports whether the site's vhost serves www.<domain> and, with
// a.CheckDNS, whether that name resolves.
func (c *Client) SiteWWW(ctx context.Context, a SiteWWWArgs) (SiteWWWResult, error) {
	return callResult[SiteWWWResult](ctx, c, ActionSiteWWW, a)
}

func (c *Client) RemoveSite(ctx context.Context, a SiteRemoveArgs) (SiteRemoveResult, error) {
	return callResult[SiteRemoveResult](ctx, c, ActionSiteRemove, a)
}

// SiteLinkedDatabase returns the database created with the site, or nil
// when it has none that meow still owns.
func (c *Client) SiteLinkedDatabase(ctx context.Context, domain string) (*SiteDatabaseRef, error) {
	return callResult[*SiteDatabaseRef](ctx, c, ActionSiteLinkedDatabase, DomainArgs{Domain: domain})
}

// Timezone returns the server's timezone and the zone names it accepts.
func (c *Client) Timezone(ctx context.Context) (TimezoneInfo, error) {
	return callResult[TimezoneInfo](ctx, c, ActionTimezoneGet, struct{}{})
}

// SetTimezone changes the server's timezone and returns the new state.
func (c *Client) SetTimezone(ctx context.Context, zone string) (TimezoneInfo, error) {
	return callResult[TimezoneInfo](ctx, c, ActionTimezoneSet, TimezoneArgs{Zone: zone})
}

// ACMEEmail returns the saved default ACME contact email.
func (c *Client) ACMEEmail(ctx context.Context) (ACMEEmailInfo, error) {
	return callResult[ACMEEmailInfo](ctx, c, ActionACMEEmailGet, struct{}{})
}

// SetACMEEmail updates or clears the saved default ACME contact email.
func (c *Client) SetACMEEmail(ctx context.Context, email string) (ACMEEmailInfo, error) {
	return callResult[ACMEEmailInfo](ctx, c, ActionACMEEmailSet, ACMEEmailArgs{Email: email})
}

func (c *Client) SystemSelfUpdate(ctx context.Context, args SelfUpdateArgs) (SelfUpdateResult, error) {
	return callResult[SelfUpdateResult](ctx, c, ActionSystemSelfUpdate, args)
}

func (c *Client) SystemSelfUpdateStatus(ctx context.Context, args SelfUpdateStatusArgs) (SelfUpdateStatus, error) {
	return callResult[SelfUpdateStatus](ctx, c, ActionSystemSelfUpdateStatus, args)
}

func (c *Client) SiteScan(ctx context.Context) (SiteScanResult, error) {
	return callResult[SiteScanResult](ctx, c, ActionSiteScan, SiteScanArgs{})
}

func (c *Client) ScanAppSite(ctx context.Context, domain, key string) (SiteScanResult, error) {
	return callResult[SiteScanResult](ctx, c, ActionSiteScan, SiteScanArgs{Domain: domain, CreationKey: key})
}

func (c *Client) WriteVhost(ctx context.Context, args VhostArgs) error {
	return c.Call(ctx, ActionNginxWriteVhost, args, nil)
}

func (c *Client) ApplySiteServing(ctx context.Context, args SiteServingArgs) error {
	return c.Call(ctx, ActionSiteServing, args, nil)
}

func (c *Client) WriteIni(ctx context.Context, args IniArgs) error {
	return c.Call(ctx, ActionPHPWriteIni, args, nil)
}

func (c *Client) PHPExtList(ctx context.Context, php string) (PHPExtListResult, error) {
	return callResult[PHPExtListResult](ctx, c, ActionPHPExtList, PHPExtListArgs{PHP: php})
}

func (c *Client) PHPExtAdd(ctx context.Context, args PHPExtArgs) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionPHPExtAdd, args)
}

func (c *Client) PHPExtRemove(ctx context.Context, args PHPExtArgs) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionPHPExtRemove, args)
}

func (c *Client) PHPList(ctx context.Context) (PHPListResult, error) {
	return c.PHPListScoped(ctx, PHPListArgs{})
}

func (c *Client) PHPListScoped(ctx context.Context, args PHPListArgs) (PHPListResult, error) {
	res, err := callResult[PHPListResult](ctx, c, ActionPHPList, args)
	var he *Error
	// An older helper can still answer the full query during a rolling update.
	if args != (PHPListArgs{}) && errors.As(err, &he) && he.Code == CodeInvalidArgs {
		return callResult[PHPListResult](ctx, c, ActionPHPList, PHPListArgs{})
	}
	return res, err
}

func (c *Client) PHPLegacy(ctx context.Context) (PHPLegacyResult, error) {
	return callResult[PHPLegacyResult](ctx, c, ActionPHPLegacy, struct{}{})
}

func (c *Client) PHPInstall(ctx context.Context, opts PHPInstallArgs) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionPHPInstall, opts)
}

// PHPPackages lists available and installed PHP packages for ver.
func (c *Client) PHPPackages(ctx context.Context, ver string) (packages.Catalog, error) {
	return callResult[packages.Catalog](ctx, c, ActionPHPPackages, PHPVersionArgs{PHP: ver})
}

// PackageStatus reads the cached upgradable package list (LEMP, or all system packages).
func (c *Client) PackageStatus(ctx context.Context, system bool) (packages.Status, error) {
	action := ActionPackageStatus
	if system {
		action = ActionPackageSystem
	}
	return callResult[packages.Status](ctx, c, action, struct{}{})
}

// PackageCheck refreshes and returns the upgradable package list (LEMP, or all system packages).
func (c *Client) PackageCheck(ctx context.Context, system bool) (packages.Status, error) {
	action := ActionPackageCheck
	if system {
		action = ActionPackageSystemCheck
	}
	return callResult[packages.Status](ctx, c, action, struct{}{})
}

// PackageUpgrade starts a package upgrade job.
func (c *Client) PackageUpgrade(ctx context.Context, scope string) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionPackageUpgrade, PackageUpgradeArgs{Scope: scope})
}

func (c *Client) PHPRemove(ctx context.Context, ver string, force bool) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionPHPRemove, PHPVersionArgs{PHP: ver, Force: force})
}

func (c *Client) PHPDefault(ctx context.Context, ver string) error {
	return c.Call(ctx, ActionPHPDefault, PHPVersionArgs{PHP: ver}, nil)
}

func (c *Client) NginxFileList(ctx context.Context) (NginxFileListResult, error) {
	return callResult[NginxFileListResult](ctx, c, ActionNginxFileList, struct{}{})
}

func (c *Client) NginxFileRead(ctx context.Context, name string) (NginxFileReadResult, error) {
	return callResult[NginxFileReadResult](ctx, c, ActionNginxFileRead, NginxFileArgs{Name: name})
}

func (c *Client) NginxFileTest(ctx context.Context, args NginxFileSaveArgs) (NginxFileTestResult, error) {
	return callResult[NginxFileTestResult](ctx, c, ActionNginxFileTest, args)
}

func (c *Client) NginxFileSave(ctx context.Context, args NginxFileSaveArgs) error {
	return c.Call(ctx, ActionNginxFileSave, args, nil)
}

func (c *Client) NginxSnippetList(ctx context.Context, domain string) (NginxSnippetListResult, error) {
	return callResult[NginxSnippetListResult](ctx, c, ActionNginxSnippetList, NginxSnippetListArgs{Domain: domain})
}

func (c *Client) NginxSnippetPreview(ctx context.Context, args NginxSnippetArgs) (NginxSnippetResult, error) {
	return callResult[NginxSnippetResult](ctx, c, ActionNginxSnippetPreview, args)
}

func (c *Client) NginxSnippetApply(ctx context.Context, args NginxSnippetArgs) (NginxSnippetResult, error) {
	return callResult[NginxSnippetResult](ctx, c, ActionNginxSnippetApply, args)
}

func (c *Client) NginxSnippetRemove(ctx context.Context, args NginxSnippetArgs) error {
	return c.Call(ctx, ActionNginxSnippetRemove, args, nil)
}

// DBNetwork reads the database server's Remote access state.
func (c *Client) DBNetwork(ctx context.Context) (DBNetworkInfo, error) {
	return callResult[DBNetworkInfo](ctx, c, ActionDBNetworkGet, struct{}{})
}

// SetDBNetwork turns Remote access on or off, restarting the database
// server, and returns the new state.
func (c *Client) SetDBNetwork(ctx context.Context, remote bool) (DBNetworkInfo, error) {
	return callResult[DBNetworkInfo](ctx, c, ActionDBNetworkSet, DBNetworkArgs{Remote: &remote})
}

func (c *Client) DBList(ctx context.Context) (DBListResult, error) {
	return callResult[DBListResult](ctx, c, ActionDBList, struct{}{})
}

func (c *Client) DBCreate(ctx context.Context, args DBCreateArgs) error {
	return c.Call(ctx, ActionDBCreate, args, nil)
}

func (c *Client) DBDrop(ctx context.Context, args DBNameArgs) error {
	return c.Call(ctx, ActionDBDrop, args, nil)
}

func (c *Client) DBUserCreate(ctx context.Context, args DBUserArgs) error {
	return c.Call(ctx, ActionDBUserCreate, args, nil)
}

func (c *Client) DBUserSetPassword(ctx context.Context, args DBUserArgs) error {
	return c.Call(ctx, ActionDBUserSetPassword, args, nil)
}

func (c *Client) DBUserDrop(ctx context.Context, args DBUserRef) error {
	return c.Call(ctx, ActionDBUserDrop, args, nil)
}

func (c *Client) DBGrantSet(ctx context.Context, args DBGrantArgs) error {
	return c.Call(ctx, ActionDBGrantSet, args, nil)
}

func (c *Client) DBGrantRevoke(ctx context.Context, args DBGrantRef) error {
	return c.Call(ctx, ActionDBGrantRevoke, args, nil)
}

func (c *Client) DBAdopt(ctx context.Context, args DBAdoptArgs) error {
	return c.Call(ctx, ActionDBAdopt, args, nil)
}

func (c *Client) CertList(ctx context.Context) (CertListResult, error) {
	return callResult[CertListResult](ctx, c, ActionCertList, struct{}{})
}

func (c *Client) CertGet(ctx context.Context, domain string) (CertGetResult, error) {
	return callResult[CertGetResult](ctx, c, ActionCertGet, DomainArgs{Domain: domain})
}

func (c *Client) CertIssue(ctx context.Context, args CertIssueArgs) (CertIssueResult, error) {
	return callResult[CertIssueResult](ctx, c, ActionCertIssue, args)
}

func (c *Client) CertRenew(ctx context.Context, domain string) (CertInfo, error) {
	return callResult[CertInfo](ctx, c, ActionCertRenew, DomainArgs{Domain: domain})
}

func (c *Client) CertUpload(ctx context.Context, args CertUploadArgs) (CertInfo, error) {
	return callResult[CertInfo](ctx, c, ActionCertUpload, args)
}

func (c *Client) CertRemove(ctx context.Context, domain string) error {
	return c.Call(ctx, ActionCertRemove, DomainArgs{Domain: domain}, nil)
}

func (c *Client) LogList(ctx context.Context) (LogListResult, error) {
	return callResult[LogListResult](ctx, c, ActionLogList, struct{}{})
}

func (c *Client) LogTail(ctx context.Context, args LogTailArgs) (LogTailResult, error) {
	return callResult[LogTailResult](ctx, c, ActionLogTail, args)
}

func (c *Client) FSList(ctx context.Context, args FileArgs) (FSListResult, error) {
	return callResult[FSListResult](ctx, c, ActionFSList, args)
}

func (c *Client) FSRead(ctx context.Context, args FileArgs) (FSReadResult, error) {
	return callResult[FSReadResult](ctx, c, ActionFSRead, args)
}

func (c *Client) FSWrite(ctx context.Context, args FSWriteArgs) error {
	return c.Call(ctx, ActionFSWrite, args, nil)
}

func (c *Client) FSMkdir(ctx context.Context, args FileArgs) error {
	return c.Call(ctx, ActionFSMkdir, args, nil)
}

func (c *Client) FSDelete(ctx context.Context, args FSDeleteArgs) error {
	return c.Call(ctx, ActionFSDelete, args, nil)
}

func (c *Client) FSRename(ctx context.Context, args FSRenameArgs) error {
	return c.Call(ctx, ActionFSRename, args, nil)
}

func (c *Client) FSUpload(ctx context.Context, args FSUploadArgs) error {
	return c.Call(ctx, ActionFSUpload, args, nil)
}

func (c *Client) CronWrite(ctx context.Context, args CronWriteArgs) error {
	return c.Call(ctx, ActionCronWrite, args, nil)
}

func (c *Client) BackupRun(ctx context.Context, args BackupRunArgs) (BackupInfo, error) {
	return callResult[BackupInfo](ctx, c, ActionBackupRun, args)
}

func (c *Client) BackupDelete(ctx context.Context, id string) error {
	return c.Call(ctx, ActionBackupDelete, BackupIDArgs{ID: id}, nil)
}

func (c *Client) BackupRestore(ctx context.Context, args BackupRestoreArgs) (BackupRestoreResult, error) {
	return callResult[BackupRestoreResult](ctx, c, ActionBackupRestore, args)
}

func (c *Client) BackupPush(ctx context.Context, args BackupPushArgs) (BackupPushResult, error) {
	return callResult[BackupPushResult](ctx, c, ActionBackupPush, args)
}

func (c *Client) BackupPull(ctx context.Context, args BackupPullArgs) (BackupPullResult, error) {
	return callResult[BackupPullResult](ctx, c, ActionBackupPull, args)
}

func (c *Client) BackupRemoteDelete(ctx context.Context, args BackupRemoteDeleteArgs) error {
	return c.Call(ctx, ActionBackupRemoteDelete, args, nil)
}

func (c *Client) BackupTargetTest(ctx context.Context, args TargetTestArgs) (TargetTestResult, error) {
	return callResult[TargetTestResult](ctx, c, ActionBackupTargetTest, args)
}

func (c *Client) ChangeFail2ban(ctx context.Context, args Fail2banChangeArgs) error {
	return c.Call(ctx, ActionFail2banChange, args, nil)
}

func (c *Client) SecurityFail2ban(ctx context.Context) (Fail2banResult, error) {
	return callResult[Fail2banResult](ctx, c, ActionSecurityFail2ban, struct{}{})
}

func (c *Client) SecurityFirewall(ctx context.Context) (FirewallResult, error) {
	return callResult[FirewallResult](ctx, c, ActionSecurityFirewall, struct{}{})
}

func (c *Client) ToolsList(ctx context.Context) (ToolListResult, error) {
	return callResult[ToolListResult](ctx, c, ActionToolsList, struct{}{})
}

func (c *Client) ToolsRun(ctx context.Context, args ToolRunArgs) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionToolsRun, args)
}

func (c *Client) ToolsStatus(ctx context.Context, args ToolStatusArgs) (ToolStatusResult, error) {
	return callResult[ToolStatusResult](ctx, c, ActionToolsStatus, args)
}

func (c *Client) DBLogging(ctx context.Context) (db.Logging, error) {
	return callResult[db.Logging](ctx, c, ActionDBLoggingGet, struct{}{})
}

func (c *Client) SetDBLogging(ctx context.Context, update db.LoggingUpdate) (db.Logging, error) {
	return callResult[db.Logging](ctx, c, ActionDBLoggingSet, update)
}
