package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"meow/internal/core/secrets"
)

func newSecretCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "secret",
		Short:   "view and rotate stored credentials",
		GroupID: groupInfo,
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "list stored credential names",
		Long:  "Print the name of every credential meow has stored, one per line, without values. Run it with sudo.",
		Args:  cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			names, err := e.creds.List()
			if err != nil {
				return err
			}
			for _, n := range names {
				fmt.Fprintln(e.out, n)
			}
			return nil
		}),
	}

	show := &cobra.Command{
		Use:     "show NAME",
		Short:   "print the value of one credential",
		Long:    "Print the stored value of credential NAME. Run it with sudo; find names with meow secret list.",
		Example: `  meow secret show example_db_password`,
		Args:    cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			val, ok, err := e.creds.Get(args[0])
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("credential %q not found", args[0])
			}
			fmt.Fprintln(e.out, val)
			return nil
		}),
	}

	rotate := &cobra.Command{
		Use:   "rotate NAME",
		Short: "rotate a database user or basic-auth credential",
		Long: `Generate a new password for credential NAME, apply it to the database user or
basic-auth login, store it and print it. NAME ends in _db_password or
_htpasswd_password, or is the part before that suffix. Run it with sudo.`,
		Example: `  meow secret rotate example_db_password
  meow secret rotate pma`,
		Args: cobra.ExactArgs(1),
		RunE: cliRun(h, func(e *cliEnv, args []string) error {
			return e.rotateSecret(args[0])
		}),
	}

	export := &cobra.Command{
		Use:   "export",
		Short: "print all credentials as NAME=VALUE lines",
		Long: `Print every stored credential as NAME=VALUE. It refuses to write to a pipe or
file, so run it with sudo in an interactive terminal.`,
		Args: cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			if !e.isTTY() {
				return errors.New("secret export: refusing to write secrets to non-TTY stdout")
			}
			names, err := e.creds.List()
			if err != nil {
				return err
			}
			for _, n := range names {
				val, ok, err := e.creds.Get(n)
				if err != nil {
					return err
				}
				if ok {
					fmt.Fprintf(e.out, "%s=%s\n", n, val)
				}
			}
			return nil
		}),
	}

	root.AddCommand(list, show, rotate, export)
	return root
}

func (e *cliEnv) rotateSecret(name string) error {
	switch {
	case strings.HasSuffix(name, "_htpasswd_password") || strings.HasSuffix(name, "_htpasswd_user"):
		base := strings.TrimSuffix(strings.TrimSuffix(name, "_htpasswd_password"), "_htpasswd_user")
		pw, err := e.stack.Login().Create(base)
		if err != nil {
			return err
		}
		fmt.Fprintf(e.out, "rotated %s_htpasswd_password\n  password: %s\n", base, pw)
		return nil

	case strings.HasSuffix(name, "_db_password") || strings.HasSuffix(name, "_db_user"):
		user := strings.TrimSuffix(strings.TrimSuffix(name, "_db_password"), "_db_user")
		return e.rotateDBUser(user)
	}

	// Allow short names if a matching key exists in the store.
	if _, ok, err := e.creds.Get(name + "_htpasswd_password"); err == nil && ok {
		pw, err := e.stack.Login().Create(name)
		if err != nil {
			return err
		}
		fmt.Fprintf(e.out, "rotated %s_htpasswd_password\n  password: %s\n", name, pw)
		return nil
	}
	if _, ok, err := e.creds.Get(name + "_db_password"); err == nil && ok {
		return e.rotateDBUser(name)
	}
	return fmt.Errorf("cannot determine credential type for %q (expected *_db_password or *_htpasswd_password)", name)
}

func (e *cliEnv) rotateDBUser(user string) error {
	if _, err := e.loadInstalled(); err != nil {
		return err
	}
	if e.stack.DB == nil {
		return errors.New("no database engine is installed")
	}
	pw, err := secrets.RandPass(24)
	if err != nil {
		return err
	}
	if err := e.stack.DB.SetPassword(e.ctx, user, "localhost", pw); err != nil {
		return err
	}
	if err := e.creds.Set(user+"_db_password", pw); err != nil {
		return err
	}
	fmt.Fprintf(e.out, "rotated %s_db_password\n  password: %s\n", user, pw)
	return nil
}
