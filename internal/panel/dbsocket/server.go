package dbsocket

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"meow/internal/core/hostdb"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// This allowlist stays explicit so adding a privileged table or SQL function
// cannot accidentally expose it to the panel.
var panelTables = map[string]bool{
	"users": true, "sessions": true, "login_failures": true, "sites": true,
	"php_settings": true, "databases": true, "db_users": true, "db_grants": true,
	"cron_entries": true, "backup_jobs": true, "backup_runs": true,
	"backup_targets": true, "recovery_codes": true, "mfa_tokens": true,
	"api_tokens": true, "audit_log": true, "monitoring_settings": true,
	"check_state": true, "incidents": true, "notification_channels": true,
	"passkeys": true, "webauthn_challenges": true, "site_https_setup": true,
	"site_creations": true, "app_site_creations": true, "ip_failures": true,
	"ip_bans": true,
}

func authorize(transaction bool, action sqlite.AuthorizerActionCode, name, detail, schema, source string) sqlite.AuthorizerReturnCode {
	if source != "" {
		return sqlite.AuthorizerDeny
	}
	switch action {
	case sqlite.AuthSelect:
		return sqlite.AuthorizerOK
	case sqlite.AuthTransaction:
		if transaction {
			return sqlite.AuthorizerOK
		}
	case sqlite.AuthRead:
		// SQLite can omit both the schema and column for a table-level
		// read, including COUNT(*) without a column predicate.
		if (schema == "main" || (schema == "" && detail == "")) && panelTables[name] {
			return sqlite.AuthorizerOK
		}
	case sqlite.AuthInsert, sqlite.AuthUpdate, sqlite.AuthDelete:
		if schema == "main" && panelTables[name] {
			return sqlite.AuthorizerOK
		}
	case sqlite.AuthFunction:
		switch strings.ToLower(detail) {
		case "count", "coalesce", "instr", "substr", "like":
			return sqlite.AuthorizerOK
		}
	}
	return sqlite.AuthorizerDeny
}

// Serve accepts connections from the systemd-owned socket. Each connection
// has its own SQLite session and can hold a transaction across requests.
func Serve(listener net.Listener, path string) error {
	const maxClients = 8
	open := make(chan struct{}, maxClients)
	for {
		socket, err := listener.Accept()
		if err != nil {
			return err
		}
		select {
		case open <- struct{}{}:
			go func() {
				defer func() { <-open }()
				defer socket.Close()
				serveClient(socket, path)
			}()
		default:
			socket.Close()
		}
	}
}

func serveClient(socket net.Conn, path string) {
	ctx := context.Background()
	db, err := hostdb.Open(path, false)
	if err != nil {
		return
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return
	}
	defer conn.Close()
	for id, limit := range map[int]int{
		sqlite3.SQLITE_LIMIT_LENGTH:     maxRequest,
		sqlite3.SQLITE_LIMIT_SQL_LENGTH: maxRequest,
		sqlite3.SQLITE_LIMIT_ATTACHED:   0,
	} {
		if _, err := sqlite.Limit(conn, id, limit); err != nil {
			return
		}
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA temp_store=MEMORY"); err != nil {
		return
	}
	session := session{conn: conn}
	if err := conn.Raw(func(raw any) error {
		return raw.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, name, detail, schema, source string) sqlite.AuthorizerReturnCode {
			return authorize(session.transaction, action, name, detail, schema, source)
		})
	}); err != nil {
		return
	}
	defer session.rollback()
	for {
		var deadline time.Time
		if session.inTransaction {
			deadline = session.txDeadline
		}
		_ = socket.SetReadDeadline(deadline)
		var req request
		if err := readFrame(socket, &req, maxRequest); err != nil {
			return
		}
		deadline = time.Now().Add(queryTimeout)
		if session.inTransaction && session.txDeadline.Before(deadline) {
			deadline = session.txDeadline
		}
		ctx, cancel := context.WithDeadline(ctx, deadline)
		reply, err := session.run(ctx, req)
		cancel()
		if err != nil {
			reply = response{Error: err.Error()}
		}
		_ = socket.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := writeFrame(socket, reply, maxResponse); err != nil {
			return
		}
	}
}

type session struct {
	conn          *sql.Conn
	transaction   bool // only the protocol's fixed transaction SQL may pass the authorizer
	inTransaction bool
	txDeadline    time.Time
}

func (s *session) rollback() {
	if s.inTransaction {
		s.transaction = true
		_, _ = s.conn.ExecContext(context.Background(), "ROLLBACK")
		s.transaction = false
	}
}

func (s *session) run(ctx context.Context, req request) (response, error) {
	switch req.Op {
	case "begin", "commit", "rollback":
		return response{}, s.control(ctx, req.Op)
	case "exec", "query":
		args := make([]any, len(req.Args))
		for i, arg := range req.Args {
			v, err := arg.Value.decode()
			if err != nil {
				return response{}, err
			}
			args[i] = v
			if arg.Name != "" {
				args[i] = sql.Named(arg.Name, v)
			}
		}
		if req.Op == "query" {
			return s.query(ctx, req.SQL, args)
		}
		res, err := s.conn.ExecContext(ctx, req.SQL, args...)
		if err != nil {
			return response{}, err
		}
		id, idErr := res.LastInsertId()
		n, rowsErr := res.RowsAffected()
		return response{Inserted: id, Affected: n}, errors.Join(idErr, rowsErr)
	default:
		return response{}, errors.New("unsupported database operation")
	}
}

func (s *session) control(ctx context.Context, op string) error {
	if (op == "begin") == s.inTransaction {
		return errors.New("invalid database transaction state")
	}
	query := "BEGIN IMMEDIATE"
	switch op {
	case "commit":
		query = "COMMIT"
	case "rollback":
		query = "ROLLBACK"
	}
	s.transaction = true
	defer func() { s.transaction = false }()
	if _, err := s.conn.ExecContext(ctx, query); err != nil {
		return err
	}
	s.inTransaction = op == "begin"
	if s.inTransaction {
		s.txDeadline = time.Now().Add(queryTimeout)
	}
	return nil
}

func (s *session) query(ctx context.Context, query string, args []any) (response, error) {
	rows, err := s.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return response{}, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return response{}, err
	}
	reply := response{Columns: cols}
	var size int
	for _, col := range cols {
		size += 6*len(col) + 8
	}
	values, dest := make([]any, len(cols)), make([]any, len(cols))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return response{}, err
		}
		row := make([]value, len(cols))
		for i, data := range values {
			v, err := encodeValue(data)
			if err != nil {
				return response{}, err
			}
			row[i] = v
			size += 2*len(v.Data) + 64
		}
		if size > maxResponse {
			return response{}, errors.New("database query result exceeds size limit")
		}
		reply.Rows = append(reply.Rows, row)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, io.EOF) {
		return response{}, err
	}
	return reply, nil
}
