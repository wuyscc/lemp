package helper

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

type phpInventory struct {
	versions []state.PHP
	fallback bool
}

func (s *Server) stateStore() state.Store {
	return state.Store{Root: s.cfg.Root, FilePath: s.cfg.StateFile, EnvPath: s.cfg.EnvFile}
}

func (s *Server) loadPHPInventory() (phpInventory, error) {
	env, err := state.Load(s.stateStore().EnvFile())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return phpInventory{versions: s.cfg.PHP, fallback: true}, nil
	case err != nil:
		return phpInventory{}, errf(rpc.CodeIO, err.Error())
	}
	for _, p := range env.PHP {
		if p.FPMService != "" && !unitRe.MatchString(p.FPMService) {
			return phpInventory{}, errf(rpc.CodeIO, fmt.Sprintf("helper: invalid PHP unit name %q", p.FPMService))
		}
		if err := checkPHPSocket(p); err != nil {
			return phpInventory{}, errf(rpc.CodeIO, err.Error())
		}
	}
	return phpInventory{versions: env.PHP}, nil
}

func checkPHPSocket(p state.PHP) error {
	if n := len(site.IsolatedSock(p.SockDir, p.Ver, strings.Repeat("a", rpc.MaxDomainLen))); n > maxSockPath {
		return fmt.Errorf("helper: php %s sock_dir %q too long: socket path would be %d bytes (max %d)", p.Ver, p.SockDir, n, maxSockPath)
	}
	return nil
}

func (i phpInventory) info(ver string) *state.PHP {
	for _, p := range i.versions {
		if p.Ver == ver {
			return &p
		}
	}
	return nil
}

func (i phpInventory) has(ver string) bool { return i.info(ver) != nil }

func (i phpInventory) defaultVersion() *state.PHP {
	if len(i.versions) == 0 {
		return nil
	}
	return &i.versions[0]
}

func (i phpInventory) service(ver string) string {
	if p := i.info(ver); p != nil {
		return p.FPMService
	}
	return "php" + ver + "-fpm"
}

func (i phpInventory) bin(ver string) string {
	if p := i.info(ver); p != nil {
		return p.FPMBin
	}
	return "php-fpm" + ver
}

func (s *Server) phpInfo(ver string) (*state.PHP, error) {
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	return inventory.info(ver), nil
}

func (s *Server) requirePHP(ver string) error {
	p, err := s.phpInfo(ver)
	if err == nil && p == nil {
		return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "version not installed"}
	}
	return err
}

// servicePHP authorizes a systemd unit and returns its PHP metadata when it
// belongs to the live inventory. Startup units unrelated to PHP remain usable
// even if the PHP inventory cannot be read.
func (s *Server) servicePHP(unit string) (*state.PHP, error) {
	if s.staticUnits[unit] {
		return nil, nil
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	if !inventory.fallback || s.units[unit] {
		for _, p := range inventory.versions {
			if p.FPMService != "" && p.FPMService == unit {
				return &p, nil
			}
		}
	}
	return nil, errf(rpc.CodeInvalidArgs, "unit not allowed")
}
