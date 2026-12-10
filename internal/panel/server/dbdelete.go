package server

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net"
	"slices"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/db"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

const (
	dbDropping = "dropping"
	dbDropped  = "dropped"
)

type registryDeletion struct {
	registryObject
	id    int64
	state string
}

func (x registryDeletion) table() string {
	if x.kind == registryDatabase {
		return "databases"
	}
	return "db_users"
}

func (x registryDeletion) isComplete(ownership *rpc.DBOwnership) bool {
	if x.state == dbDropped {
		return true
	}
	if ownership == nil {
		return false
	}
	if x.kind == registryDatabase {
		return !slices.Contains(ownership.Databases, x.name)
	}
	return !slices.Contains(ownership.Users, db.OwnedUser(x.name, x.host))
}

func (x registryDeletion) removeRow(ctx context.Context, registry interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	_, err := registry.ExecContext(ctx, "DELETE FROM "+x.table()+" WHERE id = ?", x.id)
	return err
}

func (d *dbs) setDeletionState(ctx context.Context, x registryDeletion, state string) error {
	_, err := d.db.ExecContext(ctx, "UPDATE "+x.table()+" SET deletion_state = ? WHERE id = ?", state, x.id)
	return err
}

// deleteRegistryObject records the destructive step before sending it. A
// later attempt can finish the registry change, but never sends another
// DROP against an object that might have been recreated under the same name.
// The caller holds d.mu.
func (d *dbs) deleteRegistryObject(ctx context.Context, x registryDeletion, grants []dbGrant) error {
	if x.state != "" {
		return d.resumeRegistryDeletion(ctx, x)
	}

	var mayHaveDropped bool
	plan := newStepPlan(ctx, helperErr)
	for _, grant := range grants {
		if grant.userDeletionState != "" {
			return registryDeletionPending()
		}
		plan.callReversible("revoke "+x.name+" from "+grant.User+"@"+grant.Host,
			func(ctx context.Context) error {
				return d.h.DBGrantRevoke(ctx, rpc.DBGrantRef{DB: x.name, User: grant.User, Host: grant.Host})
			},
			func(ctx context.Context) error {
				if mayHaveDropped {
					return nil
				}
				return d.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: x.name, User: grant.User, Host: grant.Host, Privileges: grant.Privileges})
			})
	}
	var marked bool
	plan.do("drop "+string(x.kind)+" "+x.name, func() error {
		if err := d.setDeletionState(ctx, x, dbDropping); err != nil {
			return err
		}
		marked = true
		var err error
		if x.kind == registryDatabase {
			err = d.h.DBDrop(ctx, rpc.DBNameArgs{Name: x.name})
		} else {
			err = d.h.DBUserDrop(ctx, rpc.DBUserRef{User: x.name, Host: x.host})
		}
		if err == nil {
			return nil
		}
		mayHaveDropped = registryDropUnconfirmed(err)
		if mayHaveDropped {
			log.Printf("database registry: drop outcome for %s %s: %v", x.kind, x.name, err)
			return api.Err(fiber.StatusBadGateway, "helper_failed",
				"The database server did not confirm the drop. Retry deletion or sync the database registry to check its status.")
		}
		return helperErr(err)
	}, nil)

	err := plan.run()
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
	defer cancel()
	if err != nil {
		if marked && !mayHaveDropped {
			if resetErr := d.setDeletionState(finish, x, ""); resetErr != nil {
				log.Printf("database registry: reset deletion of %s %s: %v", x.kind, x.name, resetErr)
			}
		}
		return err
	}
	// Persist the positive acknowledgement separately from the final DELETE.
	// If the row write fails, a retry needs no helper call or ownership check.
	if err := d.setDeletionState(finish, x, dbDropped); err != nil {
		return registryDeleteSaveError(x, err)
	}
	if err := x.removeRow(finish, d.db); err != nil {
		return registryDeleteSaveError(x, err)
	}
	return nil
}

func registryDropUnconfirmed(err error) bool {
	var call *net.OpError
	if errors.As(err, &call) && call.Op == "dial" {
		return false
	}
	var he *rpc.Error
	if errors.As(err, &he) {
		switch he.Code {
		case rpc.CodeDBFailed, rpc.CodeInvalidArgs, rpc.CodeBadRequest, rpc.CodeForbidden, rpc.CodeUnknownAction:
			return false
		}
	}
	return true
}

func registryDeleteSaveError(x registryDeletion, err error) error {
	log.Printf("database registry: %s %s dropped on the server but registry delete failed: %v", x.kind, x.name, err)
	return api.Err(fiber.StatusInternalServerError, "internal",
		"The drop succeeded, but the panel could not save the change. Retry deletion or sync the database registry.")
}

func (d *dbs) resumeRegistryDeletion(ctx context.Context, x registryDeletion) error {
	if x.state != dbDropped {
		inventory, err := d.listRegistryInventory(ctx)
		if err != nil {
			return err
		}
		if !x.isComplete(inventory.Ownership) {
			return api.Err(fiber.StatusConflict, "conflict",
				"The panel cannot confirm the drop. Check the object on the database server before continuing.")
		}
	}
	return x.removeRow(ctx, d.db)
}

func registryDeletionPending() error {
	return api.Err(fiber.StatusConflict, "conflict",
		"A database or account involved in this change has a pending deletion. Retry that deletion or sync the database registry.")
}

// completeRegistryDeletions only cleans up rows with a recorded deletion
// attempt. Import runs in the same transaction so a new owned object can be
// registered under a fresh panel ID.
func completeRegistryDeletions(ctx context.Context, tx *sql.Tx, ownership *rpc.DBOwnership) error {
	rows, err := tx.QueryContext(ctx, `SELECT 'database', id, name, '', deletion_state FROM databases WHERE deletion_state <> ''
		UNION ALL SELECT 'user', id, name, host, deletion_state FROM db_users WHERE deletion_state <> ''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var deletions []registryDeletion
	for rows.Next() {
		var x registryDeletion
		if err := rows.Scan(&x.kind, &x.id, &x.name, &x.host, &x.state); err != nil {
			return err
		}
		if x.isComplete(ownership) {
			deletions = append(deletions, x)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, x := range deletions {
		if err := x.removeRow(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}
