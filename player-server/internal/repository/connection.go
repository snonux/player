package repository

import (
	"fmt"
	"strings"
)

// Per-connection settings.
//
// SQLite keeps "PRAGMA foreign_keys" and "PRAGMA busy_timeout" per
// connection, and database/sql replaces a pooled connection whenever it
// discards one (a driver error, a query cancelled through its request
// context). A pragma set once with db.Exec is therefore lost on the
// replacement: foreign keys went back to OFF, every ON DELETE CASCADE in the
// schema silently stopped, and deleting a user left that user's sessions
// behind and valid.
//
// connectionDSN puts the settings into the DSN instead, where the driver
// applies them to every connection it opens.

// connectionPragmas are applied by the driver to each new connection.
var connectionPragmas = []string{
	"foreign_keys(1)",
	fmt.Sprintf("busy_timeout(%d)", sqliteBusyTimeoutMS),
}

// fileConnectionOptions apply only to a database in a file. Write-ahead
// logging lets readers run while a writer commits (with the old rollback
// journal every request waited for any write, and the store had to run on a
// single connection); synchronous=NORMAL is durable in WAL mode except for
// the last commits before a power cut, and avoids an fsync per commit.
// Every transaction takes the write lock when it begins (_txlock=immediate):
// a transaction that reads and then writes would otherwise fail at once with
// SQLITE_BUSY, without waiting, when another connection wrote in between.
var fileConnectionOptions = []struct{ key, option string }{
	{"_pragma=journal_mode(", "_pragma=journal_mode(WAL)"},
	{"_pragma=synchronous(", "_pragma=synchronous(NORMAL)"},
	{"_txlock=", "_txlock=immediate"},
}

// fileStoreConnections is the pool size of a store in a file. Readers share
// the database in WAL mode; writers still take turns on SQLite's lock.
const fileStoreConnections = 4

// isMemoryDSN reports whether dsn names an in-memory database. Each
// connection to one sees a database of its own, so such a store keeps a
// single connection and needs no journal settings.
func isMemoryDSN(dsn string) bool {
	return dsn == "" || strings.HasPrefix(dsn, ":memory:") || strings.HasPrefix(dsn, "file::memory:") || strings.Contains(dsn, "mode=memory")
}

// connectionDSN returns dsn with the options every connection of the store
// needs: UTC timestamps (see time_utc.go), foreign key enforcement and the
// busy timeout, and for a file the journal and locking options. An option
// the caller already set is left alone.
func connectionDSN(dsn string) string {
	dsn = utcTimesDSN(dsn)
	for _, pragma := range connectionPragmas {
		name := pragma[:strings.Index(pragma, "(")]
		if strings.Contains(dsn, "_pragma="+name+"(") {
			continue
		}
		dsn = appendDSNOption(dsn, "_pragma="+pragma)
	}
	if isMemoryDSN(dsn) {
		return dsn
	}
	for _, o := range fileConnectionOptions {
		if !strings.Contains(dsn, o.key) {
			dsn = appendDSNOption(dsn, o.option)
		}
	}
	return dsn
}

// appendDSNOption adds one query option to a DSN that may or may not have a
// query part yet.
func appendDSNOption(dsn, option string) string {
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	return dsn + separator + option
}
