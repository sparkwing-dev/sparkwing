package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"

	modernsqlite "modernc.org/sqlite"
)

// perf: SQLite compiled every statement on every call, and parsing the store's long statements took about
// 40% of the local controller's CPU during a run; this driver keeps each connection's prepared statements.
const cachedSQLiteDriver = "sparkwing-sqlite"

// safety: dynamically built statements must not grow the cache without bound; past this they run uncached.
const maxCachedStatements = 512

func init() {
	sql.Register(cachedSQLiteDriver, statementCachingDriver{})
}

type statementCachingDriver struct{}

var sqliteConnectionIdentity atomic.Uint64

func (statementCachingDriver) Open(name string) (driver.Conn, error) {
	conn, err := (&modernsqlite.Driver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return &statementCachingConn{Conn: conn, identity: sqliteConnectionIdentity.Add(1), statements: map[string]*cachedStatement{}}, nil
}

// hack: omitting ExecerContext and QueryerContext makes database/sql route every call through PrepareContext.
type statementCachingConn struct {
	driver.Conn
	identity   uint64
	statements map[string]*cachedStatement
	head, tail *cachedStatement
}

func (c *statementCachingConn) controllerConnectionID() uint64 { return c.identity }

type cachedStatement struct {
	driver.Stmt
	query      string
	prev, next *cachedStatement
	busy       bool
}

func (c *statementCachingConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *statementCachingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if cached, ok := c.statements[query]; ok && !cached.busy {
		cached.busy = true
		c.moveToFront(cached)
		return reusedStatement{cached}, nil
	}
	stmt, err := c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	if !cacheableStatement(query) {
		return stmt, nil
	}
	if _, ok := c.statements[query]; ok {
		return stmt, nil
	}
	if len(c.statements) >= maxCachedStatements {
		evicted, err := c.evictIdle()
		if err != nil {
			return nil, errors.Join(err, stmt.Close())
		}
		if !evicted {
			return stmt, nil
		}
	}
	cached := &cachedStatement{Stmt: stmt, query: query, busy: true}
	c.statements[query] = cached
	c.pushFront(cached)
	return reusedStatement{cached}, nil
}

func (c *statementCachingConn) pushFront(entry *cachedStatement) {
	entry.prev = nil
	entry.next = c.head
	if c.head != nil {
		c.head.prev = entry
	} else {
		c.tail = entry
	}
	c.head = entry
}

func (c *statementCachingConn) removeEntry(entry *cachedStatement) {
	if entry.prev != nil {
		entry.prev.next = entry.next
	} else {
		c.head = entry.next
	}
	if entry.next != nil {
		entry.next.prev = entry.prev
	} else {
		c.tail = entry.prev
	}
	entry.prev = nil
	entry.next = nil
}

func (c *statementCachingConn) moveToFront(entry *cachedStatement) {
	if c.head == entry {
		return
	}
	c.removeEntry(entry)
	c.pushFront(entry)
}

func (c *statementCachingConn) evictIdle() (bool, error) {
	for victim := c.tail; victim != nil; victim = victim.prev {
		if victim.busy {
			continue
		}
		c.removeEntry(victim)
		delete(c.statements, victim.query)
		return true, victim.Stmt.Close()
	}
	return false, nil
}

// perf: schema DDL runs once per store lifecycle and would otherwise pin hundreds of cache slots.
func cacheableStatement(query string) bool {
	i := 0
	for i < len(query) {
		switch query[i] {
		case ' ', '\t', '\r', '\n':
			i++
		case '-':
			if i+1 < len(query) && query[i+1] == '-' {
				i += 2
				for i < len(query) && query[i] != '\n' {
					i++
				}
				continue
			}
			return true
		case '/':
			if i+1 < len(query) && query[i+1] == '*' {
				end := strings.Index(query[i+2:], "*/")
				if end < 0 {
					return false
				}
				i += 2 + end + 2
				continue
			}
			return true
		default:
			start := i
			for i < len(query) && ((query[i] >= 'a' && query[i] <= 'z') || (query[i] >= 'A' && query[i] <= 'Z')) {
				i++
			}
			verb := query[start:i]
			switch {
			case strings.EqualFold(verb, "CREATE"),
				strings.EqualFold(verb, "DROP"),
				strings.EqualFold(verb, "ALTER"),
				strings.EqualFold(verb, "VACUUM"),
				strings.EqualFold(verb, "REINDEX"),
				strings.EqualFold(verb, "ANALYZE"),
				strings.EqualFold(verb, "ATTACH"),
				strings.EqualFold(verb, "DETACH"):
				return false
			default:
				return true
			}
		}
	}
	return false
}

func (c *statementCachingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *statementCachingConn) Ping(ctx context.Context) error {
	return c.Conn.(driver.Pinger).Ping(ctx)
}

func (c *statementCachingConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}

func (c *statementCachingConn) IsValid() bool {
	return c.Conn.(driver.Validator).IsValid()
}

func (c *statementCachingConn) Close() error {
	var err error
	for query, cached := range c.statements {
		err = errors.Join(err, cached.Stmt.Close())
		delete(c.statements, query)
	}
	c.head, c.tail = nil, nil
	return errors.Join(err, c.Conn.Close())
}

// safety: database/sql closes a statement after its call or its rows, which returns it to the cache; a busy
// statement is never shared, so an open cursor keeps its own.
type reusedStatement struct{ cached *cachedStatement }

func (s reusedStatement) Close() error {
	s.cached.busy = false
	return nil
}

func (s reusedStatement) NumInput() int { return s.cached.NumInput() }

func (s reusedStatement) Exec(args []driver.Value) (driver.Result, error) {
	return s.cached.Exec(args)
}

func (s reusedStatement) Query(args []driver.Value) (driver.Rows, error) {
	return s.cached.Query(args)
}

func (s reusedStatement) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.cached.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

func (s reusedStatement) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.cached.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}
