package databases

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net"
	"slices"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/txplan"
)

// DeleteDatabase drops a managed database after confirming its name and removes it from SQLite.
func (r *Registry) DeleteDatabase(id, confirm string) error {
	if err := r.requireEngine(); err != nil {
		return err
	}
	return mutate(&r.mu, func(ctx context.Context) error {
		x, err := r.GetDB(id)
		if err != nil {
			return err
		}
		if confirm != x.Name {
			return invalid(FieldError{Field: "confirm", Message: "must equal the database name"})
		}
		return r.deleteRegistryObject(ctx, registryDeletion{
			registryObject: registryObject{kind: RegistryDatabase, name: x.Name}, id: x.ID, state: x.deletionState,
		}, x.Grants)
	})
}

// DeleteDBUser drops a managed database user and removes it from SQLite.
func (r *Registry) DeleteDBUser(id string) error {
	if err := r.requireEngine(); err != nil {
		return err
	}
	return mutate(&r.mu, func(ctx context.Context) error {
		u, err := r.GetUser(id)
		if err != nil {
			return err
		}
		return r.deleteRegistryObject(ctx, registryDeletion{
			registryObject: registryObject{kind: RegistryUser, name: u.Name, host: u.Host}, id: u.ID, state: u.deletionState,
		}, nil)
	})
}

// siteDatabaseHost is the host of the account created with a site database.
const siteDatabaseHost = "localhost"

// RemoveSiteWithDatabase runs a site removal that may drop the site's
// database and forgets the dropped registry rows before any other registry
// change can see them. The caller holds the panel site mutex; the registry
// lock is taken here, so the order is always the panel site mutex then
// registry.mu. A nil registry (a server built without one) only runs remove.
func (r *Registry) RemoveSiteWithDatabase(ctx context.Context, remove func(context.Context) (rpc.SiteRemoveResult, error)) (rpc.SiteRemoveResult, error) {
	if r == nil {
		return remove(ctx)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := remove(ctx)
	if err == nil && result.Database != nil {
		r.forgetSiteDatabase(ctx, *result.Database)
	}
	return result, err
}

// forgetSiteDatabase removes the registry rows of a site database the helper
// dropped; their grants cascade. The ownership ledger no longer holds either
// object, so a sync would not bring them back. A failed write is only logged:
// the rows then show objects that are gone. The caller holds r.mu.
func (r *Registry) forgetSiteDatabase(ctx context.Context, ref rpc.SiteDatabaseRef) {
	err := func() error {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := (registryDeletion{registryObject: registryObject{kind: RegistryDatabase, name: ref.Name}}).removeByName(ctx, tx); err != nil {
			return err
		}
		if err := (registryDeletion{registryObject: registryObject{kind: RegistryUser, name: ref.User, host: siteDatabaseHost}}).removeByName(ctx, tx); err != nil {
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
		return newErr(ErrPendingDeletion)
	}
	return nil
}

type registryDeletion struct {
	registryObject
	id    int64
	state registryDeletionState
}

func (x registryDeletion) table() string {
	if x.kind == RegistryDatabase {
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
	if x.kind == RegistryDatabase {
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
	if x.kind == RegistryDatabase {
		_, err := registry.ExecContext(ctx, "DELETE FROM databases WHERE name = ?", x.name)
		return err
	}
	_, err := registry.ExecContext(ctx, "DELETE FROM db_users WHERE name = ? AND host = ?", x.name, x.host)
	return err
}

func (r *Registry) setDeletionState(ctx context.Context, x registryDeletion, state registryDeletionState) error {
	_, err := r.db.ExecContext(ctx, "UPDATE "+x.table()+" SET deletion_state = ? WHERE id = ?", state, x.id)
	return err
}

// deleteRegistryObject records the destructive step before sending it. A
// later attempt uses the recorded state and ownership ledger to finish the
// deletion without risking a drop of a replacement with the same name.
// The caller holds r.mu.
func (r *Registry) deleteRegistryObject(ctx context.Context, x registryDeletion, grants []DBGrant) error {
	if x.state.pending() {
		return r.resumeRegistryDeletion(ctx, x)
	}

	// DROP DATABASE leaves grants behind, so revoke them before the drop.
	var mayHaveDropped bool
	plan := txplan.NewPlan(ctx, helperFailure, unfinishedNote)
	for _, grant := range grants {
		if err := grant.userDeletionState.requireActive(); err != nil {
			return err
		}
		plan.CallReversible("revoke "+x.name+" from "+grant.User+"@"+grant.Host,
			func(ctx context.Context) error {
				return r.h.DBGrantRevoke(ctx, rpc.DBGrantRef{DB: x.name, User: grant.User, Host: grant.Host})
			},
			func(ctx context.Context) error {
				if mayHaveDropped {
					return nil
				}
				return r.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: x.name, User: grant.User, Host: grant.Host, Privileges: grant.Privileges})
			})
	}
	var marked bool
	plan.Do("drop "+string(x.kind)+" "+x.name, func() error {
		if err := r.setDeletionState(ctx, x, registryDeletionDropping); err != nil {
			return err
		}
		marked = true
		var err error
		if x.kind == RegistryDatabase {
			err = r.h.DBDrop(ctx, rpc.DBNameArgs{Name: x.name})
		} else {
			err = r.h.DBUserDrop(ctx, rpc.DBUserRef{User: x.name, Host: x.host})
		}
		if err == nil {
			return nil
		}
		mayHaveDropped = registryDropUnconfirmed(err)
		if mayHaveDropped {
			log.Printf("database registry: drop outcome for %s %s: %v", x.kind, x.name, err)
			return newErr(ErrDropUnconfirmed)
		}
		return helperFailure(err)
	}, nil)

	err := plan.Run()
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
	defer cancel()
	if err != nil {
		if marked && !mayHaveDropped {
			if resetErr := r.setDeletionState(finish, x, registryDeletionNone); resetErr != nil {
				log.Printf("database registry: reset deletion of %s %s: %v", x.kind, x.name, resetErr)
			}
		}
		return err
	}
	// Persist the positive acknowledgement separately from the final DELETE.
	// If the row write fails, a retry needs no helper call or ownership check.
	if err := r.setDeletionState(finish, x, registryDeletionDropped); err != nil {
		return registryDeleteSaveError(x, err)
	}
	if err := x.removeRow(finish, r.db); err != nil {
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
	return newErr(ErrDeleteNotSaved)
}

func (r *Registry) resumeRegistryDeletion(ctx context.Context, x registryDeletion) error {
	if !x.canFinalize(nil) {
		inventory, err := r.listRegistryInventory(ctx)
		if err != nil {
			return err
		}
		if !x.canFinalize(inventory.Ownership) {
			return newErr(ErrDropUnverified)
		}
	}
	return x.removeRow(ctx, r.db)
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
