// Package postgres supplies the PostgreSQL dialect for the shared command
// repository. Only an explicitly converted owner server can open a writer.
package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/lib/pq"
)

// Config is read from private server storage. Never compose a DSN or
// inherit an ambient PGHOST, service file, TLS downgrade or search path.
type Config struct {
	Host     string `json:"host"`
	Port     uint16 `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
	RootCA   string `json:"root_ca,omitempty"`
}

var (
	errConfig  = errors.New("invalid PostgreSQL configuration")
	errConnect = errors.New("PostgreSQL connection unavailable")
	// ErrFenced means another authority holds the writer, or this installation is stale.
	ErrFenced = errors.New("PostgreSQL authority unavailable")
)

func (cfg Config) connector() (*pq.Connector, error) {
	if cfg.Host == "" || cfg.Port == 0 || cfg.Database == "" || cfg.User == "" ||
		strings.ContainsAny(cfg.Host, ",@\x00") || strings.Contains(cfg.User+cfg.Database+cfg.Password, "\x00") {
		return nil, errConfig
	}
	c := pq.Config{
		Host: cfg.Host, Port: cfg.Port, Database: cfg.Database, User: cfg.User, Password: cfg.Password,
		ApplicationName: "taskline", ConnectTimeout: 10 * time.Second, ClientEncoding: "UTF8", Datestyle: "ISO, MDY",
		MinProtocolVersion: "3.0", MaxProtocolVersion: "3.0", SSLMode: pq.SSLModeVerifyFull, SSLSNI: true,
		SSLRootCert: cfg.RootCA, Runtime: map[string]string{
			"search_path": "taskline,pg_temp", "TimeZone": "UTC",
			"lock_timeout": "15s", "statement_timeout": "5min", "synchronous_commit": "on",
		},
	}
	if filepath.IsAbs(cfg.Host) {
		c.SSLMode = pq.SSLModeDisable
	} else if !filepath.IsAbs(cfg.RootCA) || cfg.Password == "" {
		return nil, errConfig
	}
	return pq.NewConnectorConfig(c)
}

// Mode determines whether a connection claims the authority lock.
type Mode uint8

// Connections used by an authority.
const (
	Reader Mode = iota
	Writer
)

// Pool connects to a dedicated database. A writer keeps its session-level
// lock for its whole lifetime and reacquires it on every reconnect.
func (cfg Config) Pool(mode Mode) (*sql.DB, error) {
	return cfg.BoundPool(mode, "")
}

// BoundPool checks the installation on every physical connection, including
// the first one established after a disconnect or a database restore.
func (cfg Config) BoundPool(mode Mode, id string) (*sql.DB, error) {
	base, err := cfg.connector()
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector{Connector: base, writer: mode == Writer, installation: id})
	db.SetMaxOpenConns(8)
	if mode == Writer {
		db.SetMaxOpenConns(1)
	}
	return db, nil
}

type connector struct {
	*pq.Connector
	writer       bool
	installation string
}

type protocol interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ExecerContext
	driver.QueryerContext
	driver.ConnPrepareContext
	driver.SessionResetter
	driver.Validator
	driver.Pinger
}

type connection struct{ protocol }

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	raw, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, errConnect
	}
	conn, ok := raw.(protocol)
	if !ok {
		return nil, errors.Join(errConnect, raw.Close())
	}
	if c.writer {
		// A second process can neither run the scheduler nor race conversion.
		_, err = conn.ExecContext(ctx, `DO $$ BEGIN
   IF NOT pg_try_advisory_lock(1730367138, 1) THEN RAISE EXCEPTION 'authority is already open'; END IF;
  END $$`, nil)
		if err != nil {
			return nil, errors.Join(ErrFenced, raw.Close())
		}
	}
	if c.installation != "" && !c.matches(ctx, conn) {
		return nil, errors.Join(ErrFenced, raw.Close())
	}
	return connection{conn}, nil
}

func (c connection) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if opts.Isolation == 0 && opts.ReadOnly {
		opts.Isolation = driver.IsolationLevel(sql.LevelRepeatableRead)
	}
	return c.protocol.BeginTx(ctx, opts)
}

func (c connection) Prepare(query string) (driver.Stmt, error) {
	return c.protocol.Prepare(dialect(query))
}

func (c connection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.protocol.PrepareContext(ctx, dialect(query))
}

func (c connection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	integers(args)
	return c.protocol.ExecContext(ctx, dialect(query), args)
}

func (c connection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	integers(args)
	return c.protocol.QueryContext(ctx, dialect(query), args)
}

// The canonical representation of a flag is the integer 0 or 1 on both engines.
func integers(args []driver.NamedValue) {
	for i, arg := range args {
		if v, ok := arg.Value.(bool); ok {
			args[i].Value = int64(0)
			if v {
				args[i].Value = int64(1)
			}
		}
	}
}

// UniqueViolation is the PostgreSQL SQLSTATE for unique and primary key collisions.
func UniqueViolation(err error) bool {
	var pg *pq.Error
	return errors.As(err, &pg) && pg.Code == "23505"
}

func (c connector) matches(ctx context.Context, conn protocol) bool {
	rows, err := conn.QueryContext(ctx, `SELECT installation=$1 AND checksum=$2 AND layout=$3
 FROM taskline.engine_state WHERE singleton`, []driver.NamedValue{
		{Ordinal: 1, Value: c.installation}, {Ordinal: 2, Value: checksum()}, {Ordinal: 3, Value: int64(layout)},
	})
	if err != nil {
		return false
	}
	values := make([]driver.Value, 1)
	err = rows.Next(values)
	allowed, ok := values[0].(bool)
	return rows.Close() == nil && err == nil && ok && allowed
}

// Purged recognizes only the application-specific SQLSTATE of the task
// tombstone guard. Other integrity failures must never look like a replay.
func Purged(err error) bool {
	var pg *pq.Error
	return errors.As(err, &pg) && pg.Code == "TL001"
}
