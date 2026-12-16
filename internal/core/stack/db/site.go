package db

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/secrets"
)

// SiteOptions permits explicit names for either half of a local database pair.
// Creation identifies a retried attempt, independently of the generated names.
type SiteOptions struct {
	Name     string `json:"db_name,omitempty"`
	User     string `json:"db_user,omitempty"`
	Creation string `json:"-"`
}

type Provisioned struct {
	Name string `json:"name"`
	User string `json:"user"`
	Pass string `json:"password"`
}

type SiteFieldFailure struct {
	Field string
	Err   error
}

func (e *SiteFieldFailure) Error() string { return e.Field + ": " + e.Err.Error() }
func (e *SiteFieldFailure) Unwrap() error { return e.Err }

func (o SiteOptions) Validate() error {
	if o.Name != "" && !ValidName(o.Name) {
		return &SiteFieldFailure{Field: "db_name", Err: invalid("invalid database name")}
	}
	if o.User != "" && !ValidUser(o.User) {
		return &SiteFieldFailure{Field: "db_user", Err: invalid("invalid database user")}
	}
	return nil
}

func siteDBName(domain string, attempt int) string {
	slug := strings.Trim(nonAlnumRE.ReplaceAllString(domain, "_"), "_")
	digest := sha256.Sum256([]byte(domain + ":" + strconv.Itoa(attempt)))
	suffix := "_" + hex.EncodeToString(digest[:5])
	const prefix = "db_"
	return prefix + slug[:min(len(slug), MaxIdent-len(prefix)-len(suffix))] + suffix
}

// SiteCredentialKey contains the full site identity in its digest, so names
// that normalize to the same slug never share a credential record.
func SiteCredentialKey(domain, creation string) string {
	digest := sha256.Sum256([]byte(domain + ":" + creation))
	return "site-db." + hex.EncodeToString(digest[:])
}

// A record with no phase is a completed allocation. This is also the
// format of credentials written before provisioning was resumable.
type siteDBPhase string

const (
	creatingSiteDB   siteDBPhase = "creating_database"
	creatingSiteUser siteDBPhase = "creating_user"
	grantingSiteDB   siteDBPhase = "granting"
	recordingSiteDB  siteDBPhase = "recording"
	cleaningSiteDB   siteDBPhase = "cleaning_database"
	droppingSiteDB   siteDBPhase = "dropping_site_database"
)

type siteDBRecord struct {
	Provisioned
	Phase     siteDBPhase `json:"phase,omitempty"`
	Candidate int         `json:"candidate,omitempty"`
	Creation  string      `json:"creation,omitempty"`
}

func readSiteDBRecord(store *secrets.Store, key string) (siteDBRecord, bool, error) {
	var record siteDBRecord
	raw, ok, err := store.Get(key)
	if err != nil || !ok {
		return record, false, err
	}
	if err := json.Unmarshal([]byte(raw), &record); err != nil ||
		!ValidName(record.Name) || !ValidUser(record.User) || !ValidPassword(record.Pass) ||
		record.Candidate < 0 || record.Candidate >= siteDBCandidates {
		return siteDBRecord{}, false, errors.New("invalid saved site database credentials")
	}
	switch record.Phase {
	case "", creatingSiteDB, creatingSiteUser, grantingSiteDB, recordingSiteDB, cleaningSiteDB, droppingSiteDB:
		return record, true, nil
	default:
		return siteDBRecord{}, false, errors.New("invalid site database provisioning phase")
	}
}

func pendingSiteDBKey(domain string) string {
	digest := sha256.Sum256([]byte(domain))
	return "site-db-pending." + hex.EncodeToString(digest[:])
}

func ReadSiteCredentials(store *secrets.Store, domain, creation string) (Provisioned, bool, error) {
	record, ok, err := readSiteDBRecord(store, SiteCredentialKey(domain, creation))
	if err != nil || !ok || record.Phase != "" {
		return Provisioned{}, false, err
	}
	return record.Provisioned, true, nil
}

func (o SiteOptions) matches(p Provisioned) error {
	if o.Name != "" && p.Name != o.Name {
		return &SiteFieldFailure{Field: "db_name", Err: invalid("this site creation already has a database name")}
	}
	if o.User != "" && p.User != o.User {
		return &SiteFieldFailure{Field: "db_user", Err: invalid("this site creation already has a database login")}
	}
	return nil
}

const siteDBCandidates = 8

// Provision creates a fresh database and local account. The credential
// record journals uncompleted work and becomes the final result at completion.
func (s Server) Provision(ctx context.Context, domain string, options ...SiteOptions) (Provisioned, error) {
	if err := ctx.Err(); err != nil {
		return Provisioned{}, err
	}
	domain = strings.ToLower(strings.TrimSpace(domain))
	if strings.Trim(nonAlnumRE.ReplaceAllString(domain, "_"), "_") == "" {
		return Provisioned{}, invalid("cannot derive a database name from the domain")
	}
	var opts SiteOptions
	if len(options) > 0 {
		opts = options[0]
	}
	if err := opts.Validate(); err != nil {
		return Provisioned{}, err
	}
	pendingKey := pendingSiteDBKey(domain)
	completedKey := SiteCredentialKey(domain, opts.Creation)
	var record siteDBRecord
	var resumed bool
	if !s.dry() {
		if s.Creds == nil {
			return Provisioned{}, errors.New("provisioning needs a credentials store")
		}
		lockCtx, unlock, err := LockSiteCredentials(ctx, s.Creds.Path)
		if err != nil {
			return Provisioned{}, err
		}
		defer unlock()
		ctx = lockCtx
		if err := ctx.Err(); err != nil {
			return Provisioned{}, err
		}

		completed, found, err := readSiteDBRecord(s.Creds, completedKey)
		if err != nil {
			return Provisioned{}, err
		}
		if found {
			switch completed.Phase {
			case "":
				if err := opts.matches(completed.Provisioned); err != nil {
					return Provisioned{}, err
				}
				return completed.Provisioned, nil
			case droppingSiteDB:
				if _, _, err := s.DropSite(ctx, domain, opts.Creation); err != nil {
					return Provisioned{}, fmt.Errorf("previous site database cleanup is incomplete: %w", err)
				}
			default:
				return Provisioned{}, errors.New("invalid completed site database record")
			}
		}
		record, resumed, err = readSiteDBRecord(s.Creds, pendingKey)
		if err != nil {
			return Provisioned{}, err
		}
		if resumed {
			if record.Phase == "" {
				return Provisioned{}, errors.New("invalid pending site database provisioning phase")
			}
			// Saving the completed credentials precedes removing the pending
			// record. A later creation must not reuse a finished allocation.
			if _, complete, err := ReadSiteCredentials(s.Creds, domain, record.Creation); err != nil {
				return Provisioned{}, err
			} else if complete {
				resumed = false
				record = siteDBRecord{}
			} else if record.Creation != opts.Creation {
				if err := s.checkAbandonedSiteDB(ctx, &record); err != nil {
					return Provisioned{}, err
				}
				resumed = false
				record = siteDBRecord{}
			} else if err := opts.matches(record.Provisioned); err != nil {
				return Provisioned{}, err
			}
		}
	}

	for candidate := record.Candidate; candidate < siteDBCandidates; candidate++ {
		if !resumed {
			generated := siteDBName(domain, candidate)
			password, err := siteDBPassword()
			if err != nil {
				return Provisioned{}, err
			}
			record = siteDBRecord{
				Provisioned: Provisioned{Name: cmp.Or(opts.Name, generated), User: cmp.Or(opts.User, generated), Pass: password},
				Candidate:   candidate,
				Creation:    opts.Creation,
			}
			if err := s.checkpointSiteDB(pendingKey, &record, creatingSiteDB); err != nil {
				return Provisioned{}, err
			}
		}
		err := s.advanceSiteDB(ctx, pendingKey, completedKey, &record, resumed)
		if err == nil {
			return record.Provisioned, nil
		}
		var collision *SiteFieldFailure
		if errors.Is(err, ErrExists) && errors.As(err, &collision) &&
			(collision.Field == "db_name" && opts.Name == "" || collision.Field == "db_user" && opts.User == "") {
			resumed = false
			continue
		}
		return Provisioned{}, err
	}
	return Provisioned{}, fmt.Errorf("could not allocate database names for %s", domain)
}

func siteDBPassword() (string, error) {
	random, err := secrets.RandPass(24)
	if err != nil {
		return "", err
	}
	// Match the MySQL root password's default-policy requirements. The
	// suffix is also safe in the site's PHP and dotenv configuration.
	return random + "aZ1!", nil
}

// siteCredentialsWait is how long LockSiteCredentials waits for another holder.
var siteCredentialsWait = 2 * time.Minute

// LockSiteCredentials serializes site database provisioning through credential
// persistence for the store at credsPath. It returns a ctx that carries the
// lock, so nested calls with it re-enter. SQL CREATE remains the authority for
// collisions with other tools or database clients.
func LockSiteCredentials(ctx context.Context, credsPath string) (context.Context, func(), error) {
	return LockSiteCredentialsWithin(ctx, credsPath, siteCredentialsWait)
}

// LockSiteCredentialsWithin is LockSiteCredentials with a caller-chosen wait,
// for callers whose own budget is shorter than the default (the panel helper
// answers within its request deadline). A busy lock returns a
// *hostlock.BusyError that names the holder.
func LockSiteCredentialsWithin(ctx context.Context, credsPath string, wait time.Duration) (context.Context, func(), error) {
	return hostlock.Acquire(ctx, hostlock.Spec{
		Path:  credsPath + ".site-db.lock",
		Label: "site database provisioning",
		Rank:  hostlock.RankSiteDB,
	}, hostlock.Options{Wait: wait})
}

// RotatePassword gives a managed account a new random password and saves it
// in store as <user>_db_password. It holds the site credentials lock that
// Provision takes, so a rotation cannot interleave with provisioning or
// another rotation. It returns the new password. In dry-run it changes
// nothing, neither the account nor the store, and returns "".
func (s Server) RotatePassword(ctx context.Context, user, host string, store *secrets.Store) (string, error) {
	if store == nil {
		return "", errors.New("rotating a password needs a credentials store")
	}
	if err := checkUser(user, host); err != nil {
		return "", err
	}
	if s.dry() {
		s.UI.DrySkip("rotate the password of " + Account(user, host))
		return "", nil
	}
	lockCtx, unlock, err := LockSiteCredentials(ctx, store.Path)
	if err != nil {
		return "", err
	}
	defer unlock()
	pw, err := siteDBPassword()
	if err != nil {
		return "", err
	}
	if err := s.SetPassword(lockCtx, user, host, pw); err != nil {
		return "", err
	}
	if err := store.Set(user+"_db_password", pw); err != nil {
		return "", err
	}
	return pw, nil
}

func (s Server) checkpointSiteDB(key string, record *siteDBRecord, phase siteDBPhase) error {
	record.Phase = phase
	if s.dry() {
		return nil
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.Creds.SetPrivate(key, string(raw))
}

func (s Server) advanceSiteDB(ctx context.Context, key, completedKey string, r *siteDBRecord, resumed bool) error {
	if resumed {
		switch r.Phase {
		case creatingSiteDB:
			// A create-only retry can succeed when the original statement did
			// not run. An occupied name remains unconfirmed.
		case cleaningSiteDB:
			exists, err := s.siteSchemaExists(ctx, r.Name)
			if err != nil {
				return err
			}
			if exists {
				return uncertainSiteDB("db_name", r.Name)
			}
			return s.finishSiteDBCollision(key, "db_user")
		default:
			done, err := s.reconcileSiteDB(ctx, r)
			if err != nil {
				return err
			}
			if done {
				return s.saveSiteDBCredentials(key, completedKey, r.Provisioned)
			}
			// Every object and ownership entry is gone. Allocate the same
			// candidate afresh rather than mutating a previously used name.
			if err := s.checkpointSiteDB(key, r, creatingSiteDB); err != nil {
				return err
			}
			resumed = false
		}
		// No account creation was confirmed on these paths. Regenerate the
		// password in case the checkpoint predates policy-aware generation.
		password, err := siteDBPassword()
		if err != nil {
			return err
		}
		r.Pass = password
	}

	if err := s.exec(ctx, "Creating database "+r.Name,
		"CREATE DATABASE `"+r.Name+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci", "1007", ""); err != nil {
		if errors.Is(err, ErrExists) {
			if resumed {
				return uncertainSiteDB("db_name", r.Name)
			}
			return s.finishSiteDBCollision(key, "db_name")
		}
		return &SiteFieldFailure{Field: "db_name", Err: err}
	}
	if err := s.checkpointSiteDB(key, r, creatingSiteUser); err != nil {
		return err
	}

	account := Account(r.User, "localhost")
	err := s.exec(ctx, "Creating database user "+r.User,
		"CREATE USER "+account+" IDENTIFIED BY '"+r.Pass+"'", "1396", "")
	if errors.Is(err, ErrExists) {
		// Only roll back after a known login collision and a CREATE DATABASE
		// acknowledged in this invocation.
		if err := s.checkpointSiteDB(key, r, cleaningSiteDB); err != nil {
			return err
		}
		if err := s.dropUnusedSiteSchema(ctx, r.Name); err != nil {
			return fmt.Errorf("cleaning up database after a login collision: %w", err)
		}
		return s.finishSiteDBCollision(key, "db_user")
	}
	if err != nil {
		var client *ClientError
		if errors.As(err, &client) && client.Num == "1819" {
			policy := &SiteFieldFailure{Field: "db_user", Err: invalid("the database server's password policy rejected the generated password")}
			// This invocation created the schema and the server explicitly
			// declined the account. Leave the pending record if cleanup fails.
			if err := s.dropUnusedSiteSchema(ctx, r.Name); err != nil {
				return errors.Join(policy, fmt.Errorf("cleaning up database after password policy rejection: %w", err))
			}
			if err := s.Creds.Delete(key); err != nil {
				return errors.Join(policy, fmt.Errorf("clearing pending database credentials: %w", err))
			}
			return policy
		}
		return &SiteFieldFailure{Field: "db_user", Err: err}
	}
	if err := s.checkpointSiteDB(key, r, grantingSiteDB); err != nil {
		return err
	}
	grant := "GRANT ALL PRIVILEGES ON " + GrantDB(r.Name) + " TO " + account
	if s.Engine == "mariadb" {
		grant = NoAutoCreateUser + grant
	}
	if err := s.exec(ctx, "Granting access to "+r.Name, grant, "", ""); err != nil {
		return err
	}
	if err := s.checkpointSiteDB(key, r, recordingSiteDB); err != nil {
		return err
	}
	if s.dry() {
		return nil
	}
	if s.Ledger != nil {
		if err := s.Ledger.Update(func(o *Owned) {
			o.Add(&o.DBs, r.Name)
			o.Add(&o.Users, OwnedUser(r.User, "localhost"))
		}); err != nil {
			return &OwnedWriteError{err}
		}
	}
	return s.saveSiteDBCredentials(key, completedKey, r.Provisioned)
}

// Call only after CREATE DATABASE succeeded in this invocation and the server
// definitively refused CREATE USER.
func (s Server) dropUnusedSiteSchema(ctx context.Context, name string) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.exec(cleanup, "Removing unused database "+name, "DROP DATABASE `"+name+"`", "", "")
}

func (s Server) saveSiteDBCredentials(pendingKey, completedKey string, p Provisioned) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := s.Creds.SetPrivate(completedKey, string(raw)); err != nil {
		return err
	}
	// If cleanup fails, the completed record remains authoritative and a
	// later creation safely replaces the stale pending record.
	_ = s.Creds.Delete(pendingKey)
	return nil
}

func uncertainSiteDB(field, name string) error {
	return &SiteFieldFailure{Field: field, Err: invalid(fmt.Sprintf(
		"an interrupted database provisioning step could not confirm ownership of %q; inspect the object before retrying", name))}
}

func (s Server) finishSiteDBCollision(key, field string) error {
	if !s.dry() {
		if err := s.Creds.Delete(key); err != nil {
			return err
		}
	}
	return &SiteFieldFailure{Field: field, Err: ErrExists}
}

func (s Server) siteSchemaExists(ctx context.Context, name string) (bool, error) {
	return s.siteObjectExists(ctx, "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = '"+name+"'")
}

func (s Server) siteObjectExists(ctx context.Context, sql string) (bool, error) {
	out, err := s.query(ctx, sql)
	if err != nil {
		return false, ClientFailure(out, err)
	}
	switch strings.TrimSpace(string(out)) {
	case "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errors.New("could not verify objects for interrupted site database provisioning")
	}
}

// Reconciliation never grants access or claims ownership on the strength
// of matching names. A grant acknowledgement plus an already written ledger
// lets us publish the pending result without making any live mutations.
func (s Server) reconcileSiteDB(ctx context.Context, r *siteDBRecord) (bool, error) {
	state, err := s.inspectSiteDB(ctx, r)
	if err != nil {
		return false, err
	}
	if r.Phase == recordingSiteDB && state.schema && state.user &&
		(s.Ledger == nil || state.schemaRecorded && state.userRecorded) {
		return true, nil
	}
	if state.schema || state.schemaRecorded {
		return false, uncertainSiteDB("db_name", r.Name)
	}
	if state.user || state.userRecorded {
		return false, uncertainSiteDB("db_user", r.User)
	}
	return false, nil
}

// A new creation can proceed only after the old one has no resources or
// ownership entries left to reconcile. Its credentials are never reused.
func (s Server) checkAbandonedSiteDB(ctx context.Context, r *siteDBRecord) error {
	state, err := s.inspectSiteDB(ctx, r)
	if err != nil {
		return err
	}
	if state.schema || state.schemaRecorded {
		return priorSiteDB("db_name", r.Name)
	}
	if state.user || state.userRecorded {
		return priorSiteDB("db_user", r.User)
	}
	return nil
}

type siteDBState struct {
	schema, user                 bool
	schemaRecorded, userRecorded bool
}

func (s Server) inspectSiteDB(ctx context.Context, r *siteDBRecord) (siteDBState, error) {
	schema, err := s.siteSchemaExists(ctx, r.Name)
	if err != nil {
		return siteDBState{}, err
	}
	state := siteDBState{schema: schema}
	// These phases either attempted no login creation or recorded a
	// collision proving the named account belongs to someone else.
	mayHaveCreatedUser := r.Phase != creatingSiteDB && r.Phase != cleaningSiteDB
	if mayHaveCreatedUser {
		state.user, err = s.siteUserExists(ctx, r.User)
		if err != nil {
			return siteDBState{}, err
		}
	}
	if s.Ledger != nil {
		owned, err := s.Ledger.Snapshot()
		if err != nil {
			return siteDBState{}, &OwnedWriteError{err}
		}
		state.schemaRecorded = slices.Contains(owned.DBs, r.Name)
		state.userRecorded = mayHaveCreatedUser && slices.Contains(owned.Users, OwnedUser(r.User, "localhost"))
	}
	return state, nil
}

func priorSiteDB(field, name string) error {
	return &SiteFieldFailure{Field: field, Err: invalid(fmt.Sprintf(
		"an earlier site creation has unfinished database provisioning for %q; reconcile the database server and ownership ledger before retrying", name))}
}

func (s Server) siteUserExists(ctx context.Context, user string) (bool, error) {
	return s.siteObjectExists(ctx, "SELECT COUNT(*) FROM mysql.user WHERE User = '"+user+"' AND Host = 'localhost'")
}
