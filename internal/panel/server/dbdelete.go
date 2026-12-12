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

func (d *databaseRegistry) deleteDatabase(id, confirm string) error {
	if err := d.needEngine(); err != nil {
		return err
	}
	return mutate(&d.mu, func(ctx context.Context) error {
		x, err := d.getDB(id)
		if err != nil {
			return err
		}
		if confirm != x.Name {
			return invalid(api.FieldError{Field: "confirm", Message: "must equal the database name"})
		}
		return d.deleteRegistryObject(ctx, registryDeletion{
			registryObject: registryObject{kind: registryDatabase, name: x.Name}, id: x.ID, state: x.deletionState,
		}, x.Grants)
	})
}

func (d *databaseRegistry) deleteDBUser(id string) error {
	if err := d.needEngine(); err != nil {
		return err
	}
	return mutate(&d.mu, func(ctx context.Context) error {
		u, err := d.getUser(id)
		if err != nil {
			return err
		}
		return d.deleteRegistryObject(ctx, registryDeletion{
			registryObject: registryObject{kind: registryUser, name: u.Name, host: u.Host}, id: u.ID, state: u.deletionState,
		}, nil)
	})
}

// siteDatabaseHost is the host of the account created with a site database.
const siteDatabaseHost = "localhost"

// removeSiteWithDatabase runs a site removal that may drop the site's
// database and forgets the dropped registry rows before any other registry
// change can see them. The caller holds the panel site mutex; the registry
// lock is taken here, so the order is always the panel site mutex then
// registry.mu. A nil registry (a server built without one) only runs remove.
func (d *databaseRegistry) removeSiteWithDatabase(ctx context.Context, remove func(context.Context) (rpc.SiteRemoveResult, error)) (rpc.SiteRemoveResult, error) {
	if d == nil {
		return remove(ctx)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := remove(ctx)
	if err == nil && result.Database != nil {
		d.forgetSiteDatabase(ctx, *result.Database)
	}
	return result, err
}

// forgetSiteDatabase removes the registry rows of a site database the helper
// dropped; their grants cascade. The ownership ledger no longer holds either
// object, so a sync would not bring them back. A failed write is only logged:
// the rows then show objects that are gone. The caller holds d.mu.
func (d *databaseRegistry) forgetSiteDatabase(ctx context.Context, ref rpc.SiteDatabaseRef) {
	err := func() error {
		tx, err := d.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := (registryDeletion{registryObject: registryObject{kind: registryDatabase, name: ref.Name}}).removeByName(ctx, tx); err != nil {
			return err
		}
		if err := (registryDeletion{registryObject: registryObject{kind: registryUser, name: ref.User, host: siteDatabaseHost}}).removeByName(ctx, tx); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("database registry: forget site database %s and user %s: %v", ref.Name, ref.User, err)
	}
}

type registryDeletionState string

const (
	registryDeletionNone     registryDeletionState = ""
	registryDeletionDropping registryDeletionState = "dropping"
	registryDeletionDropped  registryDeletionState = "dropped"
)

func (state registryDeletionState) pending() bool {
	return state != registryDeletionNone
}

func (state registryDeletionState) requireActive() error {
	if state.pending() {
		return api.Err(fiber.StatusConflict, "conflict",
			"A database or account involved in this change has a pending deletion. Retry that deletion or sync the database registry.")
	}
	return nil
}

type registryDeletion struct {
	registryObject
	id    int64
	state registryDeletionState
}

func (x registryDeletion) table() string {
	if x.kind == registryDatabase {
		return "databases"
	}
	return "db_users"
}

// canFinalize requires a recorded attempt and either a drop acknowledgement
// or ownership evidence that the helper has released the identity.
func (x registryDeletion) canFinalize(ownership *rpc.DBOwnership) bool {
	if x.state == registryDeletionDropped {
		return true
	}
	if !x.state.pending() || ownership == nil {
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

// removeByName deletes the row of the object's name (and host, for an
// account) without needing its panel ID.
func (x registryDeletion) removeByName(ctx context.Context, registry interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	if x.kind == registryDatabase {
		_, err := registry.ExecContext(ctx, "DELETE FROM databases WHERE name = ?", x.name)
		return err
	}
	_, err := registry.ExecContext(ctx, "DELETE FROM db_users WHERE name = ? AND host = ?", x.name, x.host)
	return err
}

func (d *databaseRegistry) setDeletionState(ctx context.Context, x registryDeletion, state registryDeletionState) error {
	_, err := d.db.ExecContext(ctx, "UPDATE "+x.table()+" SET deletion_state = ? WHERE id = ?", state, x.id)
	return err
}

// deleteRegistryObject records the destructive step before sending it. A
// later attempt uses the recorded state and ownership ledger to finish the
// deletion without risking a drop of a replacement with the same name.
// The caller holds d.mu.
func (d *databaseRegistry) deleteRegistryObject(ctx context.Context, x registryDeletion, grants []dbGrant) error {
	if x.state.pending() {
		return d.resumeRegistryDeletion(ctx, x)
	}

	// DROP DATABASE leaves grants behind, so revoke them before the drop.
	var mayHaveDropped bool
	plan := newStepPlan(ctx, helperErr)
	for _, grant := range grants {
		if err := grant.userDeletionState.requireActive(); err != nil {
			return err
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
		if err := d.setDeletionState(ctx, x, registryDeletionDropping); err != nil {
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
			if resetErr := d.setDeletionState(finish, x, registryDeletionNone); resetErr != nil {
				log.Printf("database registry: reset deletion of %s %s: %v", x.kind, x.name, resetErr)
			}
		}
		return err
	}
	// Persist the positive acknowledgement separately from the final DELETE.
	// If the row write fails, a retry needs no helper call or ownership check.
	if err := d.setDeletionState(finish, x, registryDeletionDropped); err != nil {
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

func (d *databaseRegistry) resumeRegistryDeletion(ctx context.Context, x registryDeletion) error {
	if !x.canFinalize(nil) {
		inventory, err := d.listRegistryInventory(ctx)
		if err != nil {
			return err
		}
		if !x.canFinalize(inventory.Ownership) {
			return api.Err(fiber.StatusConflict, "conflict",
				"The panel cannot confirm the drop. Check the object on the database server before continuing.")
		}
	}
	return x.removeRow(ctx, d.db)
}

// completeRegistryDeletions only cleans up rows with a recorded deletion
// attempt. Import runs in the same transaction so a new owned object can be
// registered under a fresh panel ID.
func completeRegistryDeletions(ctx context.Context, tx *sql.Tx, ownership *rpc.DBOwnership) error {
	rows, err := tx.QueryContext(ctx, `SELECT 'database', id, name, '', deletion_state FROM databases WHERE deletion_state <> ?
		UNION ALL SELECT 'user', id, name, host, deletion_state FROM db_users WHERE deletion_state <> ?`,
		registryDeletionNone, registryDeletionNone)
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
		if x.canFinalize(ownership) {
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
