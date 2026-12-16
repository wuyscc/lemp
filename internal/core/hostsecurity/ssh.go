package hostsecurity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/sys"
)

type SSHSettings struct {
	Port        int    `json:"port"`
	Password    bool   `json:"password"`
	Interactive bool   `json:"interactive"`
	RootLogin   string `json:"root_login"`
	MaxTries    int    `json:"max_tries"`
	Grace       int    `json:"grace"`
}

// SSHArgs is the API/RPC input for staging SSH settings. Pointer booleans
// distinguish omitted fields from explicit false during request validation.
type SSHArgs struct {
	Port        int    `json:"port" validate:"required,min=1,max=65535"`
	Password    *bool  `json:"password" validate:"required"`
	Interactive *bool  `json:"interactive" validate:"required"`
	RootLogin   string `json:"root_login" validate:"required,oneof=no prohibit-password yes forced-commands-only"`
	MaxTries    int    `json:"max_tries" validate:"required,min=1,max=20"`
	Grace       int    `json:"grace" validate:"required,min=5,max=600"`
}

type SSHStatus struct {
	SSHSettings
	Installed  bool     `json:"installed"`
	Available  bool     `json:"available"`
	Ports      []int    `json:"ports"`
	PublicKey  bool     `json:"public_key"`
	Service    string   `json:"service"`
	Socket     bool     `json:"socket"`
	Editable   bool     `json:"editable"`
	Pending    *Pending `json:"pending"`
	LastChange *Outcome `json:"last_change"`
}

func parseSSH(out string) SSHStatus {
	var st SSHStatus
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "port":
			if port, err := strconv.Atoi(f[1]); err == nil {
				st.Ports = append(st.Ports, port)
			}
		case "passwordauthentication":
			st.Password = f[1] == "yes"
		case "kbdinteractiveauthentication":
			st.Interactive = f[1] == "yes"
		case "pubkeyauthentication":
			st.PublicKey = f[1] == "yes"
		case "permitrootlogin":
			st.RootLogin = f[1]
			if f[1] == "without-password" {
				st.RootLogin = "prohibit-password"
			}
		case "maxauthtries":
			st.MaxTries, _ = strconv.Atoi(f[1])
		case "logingracetime":
			st.Grace, _ = strconv.Atoi(f[1])
		}
	}
	if len(st.Ports) > 0 {
		st.Port = st.Ports[0]
	}
	return st
}

func (t trialManager) sshConfig(ctx context.Context) (SSHStatus, error) {
	out, err := t.run(ctx, "sshd", "-T")
	return parseSSH(out), err
}

// DetectSSHPort detects the configured SSH port via `sshd -T` or
// /etc/ssh/sshd_config under m.Root, defaulting to 22.
func (m Manager) DetectSSHPort(ctx context.Context) int {
	return m.trials().detectSSHPort(ctx)
}

func (t trialManager) detectSSHPort(ctx context.Context) int {
	if t.Runner != nil {
		if st, err := t.sshConfig(ctx); err == nil {
			for _, p := range st.Ports {
				if p >= 1 && p <= 65535 {
					return p
				}
			}
		}
	}
	if data, err := os.ReadFile(t.path("/etc/ssh/sshd_config")); err == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(strings.SplitN(line, "#", 2)[0])
			if len(fields) >= 2 && strings.EqualFold(fields[0], "port") {
				if p, err := strconv.Atoi(fields[1]); err == nil && p >= 1 && p <= 65535 {
					return p
				}
			}
		}
	}
	return 22
}

// DetectSSHPort detects the configured SSH port via `sshd -T` or
// /etc/ssh/sshd_config, defaulting to 22.
func DetectSSHPort(ctx context.Context, runner sys.Runner) int {
	return (Manager{Runner: runner}).DetectSSHPort(ctx)
}

func (m Manager) SSH(ctx context.Context) (SSHStatus, error) {
	return m.trials().ssh(ctx)
}

func (t trialManager) ssh(ctx context.Context) (SSHStatus, error) {
	st, err := t.sshConfig(ctx)
	if err != nil {
		_, fileErr := os.Stat(t.path("/etc/ssh/sshd_config"))
		return SSHStatus{Installed: fileErr == nil}, nil
	}
	st.Installed, st.Available = true, true
	for _, unit := range []string{"ssh.socket", "sshd.socket", "ssh.service", "sshd.service"} {
		if t.active(ctx, unit) {
			st.Service = unit
			st.Socket = strings.HasSuffix(unit, ".socket")
			break
		}
	}
	// Compare the global view with the host's source directives. Match blocks
	// can materially change authentication and are left to their owner.
	st.LastChange = t.lastChange("ssh")
	st.Editable = st.Service != "" && len(st.Ports) == 1 && t.simpleSSHConfig(false) == nil
	if p, pErr := t.pending(); p != nil && pErr == nil && p.Kind == "ssh" {
		st.Pending = &p.Pending
	}
	return st, err
}

func (t trialManager) simpleSSHConfig(changePort bool) error {
	files, err := filepath.Glob(t.path("/etc/ssh/sshd_config.d/*.conf"))
	if err != nil {
		return err
	}
	files = append([]string{t.path("/etc/ssh/sshd_config")}, files...)
	cryptoIncluded, includeFound := false, false
	for i := 0; i < len(files); i++ {
		path := files[i]
		if path == t.path(sshFile) {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			f := strings.Fields(strings.SplitN(line, "#", 2)[0])
			if len(f) < 2 {
				continue
			}
			switch strings.ToLower(f[0]) {
			case "match":
				return conflictError("host-specific SSH Match blocks require manual management")
			case "authenticationmethods":
				if len(f) != 2 || f[1] != "any" {
					return conflictError("custom SSH authentication flows require manual management")
				}
			case "include":
				if !cryptoIncluded && t.Family == "rhel" && len(f) == 2 && f[1] == "/etc/crypto-policies/back-ends/opensshserver.config" {
					files = append(files, t.path(f[1]))
					cryptoIncluded = true
					continue
				}
				if i != 0 || len(f) != 2 || (f[1] != "/etc/ssh/sshd_config.d/*.conf" && f[1] != "sshd_config.d/*.conf") {
					return conflictError("custom SSH includes require manual management")
				}
				includeFound = true
			case "port", "listenaddress":
				if changePort {
					return conflictError("move custom Port or ListenAddress directives out of the SSH configuration before changing ports in Meow")
				}
			}
		}
	}
	if !includeFound {
		return conflictError("the SSH configuration does not include sshd_config.d drop-ins")
	}
	return nil
}

func yesno(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func sshConfig(u SSHSettings, ports []int) string {
	var b strings.Builder
	b.WriteString(managed)
	for _, p := range ports {
		fmt.Fprintf(&b, "Port %d\n", p)
	}
	fmt.Fprintf(&b, "PasswordAuthentication %s\nKbdInteractiveAuthentication %s\nPermitRootLogin %s\nMaxAuthTries %d\nLoginGraceTime %d\n",
		yesno(u.Password), yesno(u.Interactive), u.RootLogin, u.MaxTries, u.Grace)
	return b.String()
}

func socketConfig(ports []int) string {
	var b strings.Builder
	b.WriteString(managed + "[Socket]\nListenStream=\n")
	for _, p := range ports {
		fmt.Fprintf(&b, "ListenStream=%d\n", p)
	}
	return b.String()
}

func sshPortJail(ports []int) string {
	text := managed + "[sshd]\nport = "
	for i, p := range ports {
		if i > 0 {
			text += ","
		}
		text += strconv.Itoa(p)
	}
	return text + "\n"
}

func (t trialManager) reloadSSH(ctx context.Context, st *staged) error {
	if _, err := t.run(ctx, "sshd", "-t"); err != nil {
		return err
	}
	if st.Socket {
		if len(st.Ports) == 1 {
			service := strings.TrimSuffix(st.Unit, ".socket") + ".service"
			if t.active(ctx, service) {
				_, err := t.run(ctx, "systemctl", "reload", service)
				return err
			}
			return nil
		}
		if _, err := t.run(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
		// Ubuntu's non-accepting socket hands listeners to ssh.service.
		// Stop the service's listener before re-opening the socket. The
		// shipped service uses KillMode=process, preserving sessions.
		service := strings.TrimSuffix(st.Unit, ".socket") + ".service"
		if t.active(ctx, service) {
			out, err := t.run(ctx, "systemctl", "show", "-p", "KillMode", "--value", service)
			if err != nil || strings.TrimSpace(out) != "process" {
				return errors.New("the SSH socket service cannot safely preserve existing sessions")
			}
			if _, err := t.run(ctx, "systemctl", "stop", service); err != nil {
				return err
			}
		}
		_, err := t.run(ctx, "systemctl", "restart", st.Unit)
		return err
	}
	_, err := t.run(ctx, "systemctl", "reload", st.Unit)
	return err
}

func (t trialManager) customSocket(ctx context.Context, unit string) bool {
	paths, err := t.run(ctx, "systemctl", "show", "-p", "DropInPaths", "--value", unit)
	if err != nil {
		return true
	}
	for _, path := range strings.Fields(paths) {
		if path != sshSocketFile && (strings.HasPrefix(path, "/etc/") || strings.HasPrefix(path, "/run/systemd/system/")) {
			return true
		}
	}
	return false
}

func (t trialManager) verifySSHPorts(ctx context.Context, ports []int, unit string) error {
	return t.waitSSHPorts(ctx, ports, nil, unit)
}

func (t trialManager) waitSSHPorts(ctx context.Context, ports, retired []int, unit string) error {
	checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for {
		err := t.inspectSSHPorts(checkCtx, ports, unit)
		if err == nil {
			err = t.inspectRetiredSSHPorts(checkCtx, retired)
			if err == nil {
				return nil
			}
		}
		select {
		case <-checkCtx.Done():
			return err
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (t trialManager) inspectSSHPorts(ctx context.Context, ports []int, unit string) error {
	listen := ""
	if strings.HasSuffix(unit, ".socket") {
		var err error
		listen, err = t.run(ctx, "systemctl", "show", "-p", "Listen", "--value", unit)
		if err != nil || !t.active(ctx, unit) {
			return errors.New("SSH socket listeners could not be read")
		}
	}
	for _, port := range ports {
		suffix := ":" + strconv.Itoa(port)
		out, err := t.run(ctx, "ss", "-H", "-lntp", "sport", "=", suffix)
		if err != nil {
			return err
		}
		if strings.Contains(out, "\"sshd") {
			continue
		}
		if listen != "" && strings.Contains(out, "\"systemd\"") {
			found := slices.ContainsFunc(strings.Fields(listen), func(address string) bool {
				return strings.HasSuffix(address, suffix)
			})
			if found {
				continue
			}
		}
		return fmt.Errorf("SSH listener on port %d could not be verified", port)
	}
	return nil
}

func (t trialManager) inspectRetiredSSHPorts(ctx context.Context, retired []int) error {
	for _, port := range retired {
		out, err := t.run(ctx, "ss", "-H", "-lntp", "sport", "=", ":"+strconv.Itoa(port))
		if err != nil {
			return err
		}
		if strings.Contains(out, "\"sshd") || strings.Contains(out, "\"systemd\"") {
			return fmt.Errorf("the old SSH listener on port %d is still running", port)
		}
	}
	return nil
}

func (m Manager) StageSSHArgs(ctx context.Context, args SSHArgs) (*Pending, error) {
	if args.Password == nil || args.Interactive == nil {
		return nil, validationError("both SSH password and keyboard-interactive settings are required")
	}
	return m.trials().stageSSH(ctx, SSHSettings{
		Port: args.Port, Password: *args.Password, Interactive: *args.Interactive,
		RootLogin: args.RootLogin, MaxTries: args.MaxTries, Grace: args.Grace,
	})
}

func (m Manager) StageSSH(ctx context.Context, u SSHSettings) (*Pending, error) {
	return m.trials().stageSSH(ctx, u)
}

func (t trialManager) stageSSH(ctx context.Context, u SSHSettings) (*Pending, error) {
	if u.Port < 1 || u.Port > 65535 {
		return nil, validationFieldError("port", "SSH port must be between 1 and 65535")
	}
	if u.MaxTries < 1 || u.MaxTries > 20 {
		return nil, validationFieldError("max_tries", "max auth tries must be between 1 and 20")
	}
	if u.Grace < 5 || u.Grace > 600 {
		return nil, validationFieldError("grace", "login grace time must be between 5 and 600 seconds")
	}
	if !slices.Contains([]string{"no", "prohibit-password", "yes", "forced-commands-only"}, u.RootLogin) {
		return nil, validationFieldError("root_login", "invalid root login policy")
	}
	ctx, unlock, err := t.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	current, err := t.ssh(ctx)
	if err != nil || !current.Editable {
		return nil, errors.Join(err, conflictError("the SSH service requires manual management"))
	}
	if u.RootLogin != "no" && u.RootLogin != "prohibit-password" && u.RootLogin != current.RootLogin {
		return nil, validationFieldError("root_login", "choose disabled or keys only for remote root login")
	}
	if !u.Password && !u.Interactive && !current.PublicKey {
		return nil, validationError("no enabled authentication method would remain")
	}
	if u == current.SSHSettings {
		return nil, validationError("no SSH settings changed")
	}
	portChange := u.Port != current.Port
	if err := t.simpleSSHConfig(portChange); err != nil {
		return nil, err
	}
	ports := []int{u.Port}
	if portChange {
		bound, err := t.run(ctx, "ss", "-H", "-lnt", "sport", "=", ":"+strconv.Itoa(u.Port))
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(bound) != "" {
			return nil, conflictError(fmt.Sprintf("TCP port %d already has a listener", u.Port))
		}
		ports = []int{current.Port, u.Port}
	}
	st := &staged{Pending: Pending{Kind: "ssh", Ports: ports}, Unit: current.Service, Socket: current.Socket}
	var stagePorts, finalPorts []int
	before, err := t.owned(sshFile)
	if err != nil {
		return nil, err
	}
	if portChange || strings.Contains(before, "\nPort ") {
		stagePorts, finalPorts = ports, []int{u.Port}
	}
	stage := map[string]string{sshFile: sshConfig(u, stagePorts)}
	st.Final = map[string]string{sshFile: sshConfig(u, finalPorts)}
	if portChange {
		// The native firewall can carry both listeners in the same transaction.
		if nft, err := t.owned(nftFile); err != nil {
			return nil, err
		} else if nft != "" {
			additional, err := nftExtra(nft)
			if err != nil {
				return nil, err
			}
			stage[nftFile] = renderNft(ports, additional)
			st.Final[nftFile] = renderNft([]int{u.Port}, additional)
		}
		if t.active(ctx, "fail2ban.service") {
			stage[sshJailFile], st.Final[sshJailFile] = sshPortJail(ports), sshPortJail([]int{u.Port})
		}
		if st.Socket {
			if st.Unit != "ssh.socket" || t.customSocket(ctx, st.Unit) {
				return nil, conflictError("this SSH socket layout requires manual port management")
			}
			stage[sshSocketFile], st.Final[sshSocketFile] = socketConfig(ports), socketConfig([]int{u.Port})
		}
		if t.Family == "rhel" {
			st.Label, err = t.sshLabelNeeded(ctx, u.Port)
			if err != nil {
				return nil, err
			}
		}
	}
	return t.stageTrial(ctx, st, func(ctx context.Context) error {
		return t.applySSHStage(ctx, st, stage, u)
	})
}

func (t trialManager) commitSSH(ctx context.Context, st *staged) error {
	if err := t.files(st.Final); err != nil {
		return err
	}
	if err := t.reloadSSH(ctx, st); err != nil {
		return err
	}
	last := len(st.Ports) - 1
	if err := t.waitSSHPorts(ctx, st.Ports[last:], st.Ports[:last], st.Unit); err != nil {
		return err
	}
	if nft, ok := st.Final[nftFile]; ok {
		if err := t.loadNft(ctx, nft); err != nil {
			return err
		}
	}
	return t.reloadJails(ctx)
}

func (t trialManager) recoverSSH(ctx context.Context, st *staged, boot bool) error {
	var err error
	if st.Label != 0 {
		err = t.removeSSHLabel(ctx, st.Label)
	}
	if boot {
		return err
	}
	if nft, ok := st.Previous[nftFile]; ok {
		err = errors.Join(err, t.restoreNft(ctx, nft))
	}
	if reloadErr := t.reloadSSH(ctx, st); reloadErr != nil {
		err = errors.Join(err, reloadErr)
	} else {
		err = errors.Join(err, t.waitSSHPorts(ctx, st.Ports[:1], st.Ports[1:], st.Unit))
	}
	return errors.Join(err, t.reloadJails(ctx))
}

func (t trialManager) applySSHStage(ctx context.Context, st *staged, stage map[string]string, wanted SSHSettings) error {
	if st.Label != 0 {
		if _, err := t.run(ctx, "semanage", "port", "-a", "-t", "ssh_port_t", "-p", "tcp", strconv.Itoa(st.Label)); err != nil {
			return err
		}
	}
	// Keep the persisted firewall at its confirmed value during the trial.
	nft := stage[nftFile]
	delete(stage, nftFile)
	if nft != "" {
		if err := t.loadNft(ctx, nft); err != nil {
			return err
		}
	}
	if err := t.files(stage); err != nil {
		return err
	}
	effective, err := t.sshConfig(ctx)
	effective.Port = wanted.Port
	if err != nil || wanted != effective.SSHSettings || !slices.Equal(st.Ports, effective.Ports) {
		return errors.Join(err, errors.New("the SSH configuration did not take the requested values"))
	}
	if err := t.reloadSSH(ctx, st); err != nil {
		return err
	}
	return errors.Join(t.verifySSHPorts(ctx, st.Ports, st.Unit), t.reloadJails(ctx))
}

func (t trialManager) sshLabelNeeded(ctx context.Context, port int) (int, error) {
	mode, err := t.run(ctx, "getenforce")
	if err != nil || strings.TrimSpace(mode) == "Disabled" {
		return 0, err
	}
	out, err := t.run(ctx, "semanage", "port", "-l")
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "tcp" {
			continue
		}
		for _, item := range f[2:] {
			s := strings.Trim(item, ",")
			lo, hi, interval := strings.Cut(s, "-")
			a, _ := strconv.Atoi(lo)
			b, _ := strconv.Atoi(hi)
			if a != port && !(interval && a <= port && port <= b) {
				continue
			}
			if f[0] == "ssh_port_t" {
				return 0, nil
			}
			if !interval || (f[0] != "unreserved_port_t" && f[0] != "reserved_port_t" && f[0] != "ephemeral_port_t") {
				return 0, conflictError(fmt.Sprintf("TCP port %d has a pre-existing SELinux assignment", port))
			}
		}
	}
	return port, nil
}

func (t trialManager) removeSSHLabel(ctx context.Context, port int) error {
	out, err := t.run(ctx, "semanage", "port", "-l", "-C")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "ssh_port_t" && f[1] == "tcp" && slices.Contains(strings.Split(strings.Join(f[2:], ""), ","), strconv.Itoa(port)) {
			_, err = t.run(ctx, "semanage", "port", "-d", "-p", "tcp", strconv.Itoa(port))
			return err
		}
	}
	return nil
}
