package app

import "github.com/Diaszano/pgscope/internal/domain/fault"

// ErrDatabaseUnavailable is the public error of a database that cannot be reached now.
func ErrDatabaseUnavailable() *fault.Error {
	return fault.New("DATABASE_UNAVAILABLE", "The database is temporarily unavailable.", true)
}

// ErrPoolCapacity is the public error of a call that waited too long for a pool or a connection.
func ErrPoolCapacity() *fault.Error {
	return fault.New("POOL_CAPACITY_EXCEEDED", "The database connection pool is at capacity.", true)
}

// ErrExtensionNotInstalled is the public error of a database without an extension that a tool needs.
func ErrExtensionNotInstalled(name string) *fault.Error {
	message := "The " + name + " extension is not installed in this database. Install it with CREATE EXTENSION " + name
	if name == "pg_stat_statements" { // it only collects when the server loads it at start
		message += "; the server also needs shared_preload_libraries = 'pg_stat_statements'"
	}
	return fault.New("EXTENSION_NOT_INSTALLED", message+".", false)
}

// ErrObjectNotFound is the public error of an object that does not exist or that the database user cannot see.
func ErrObjectNotFound() *fault.Error {
	return fault.New("OBJECT_NOT_FOUND", "The object was not found, or the database user cannot see it.", false)
}

// ErrQueryTimeout is the public error of a query that ran out of time, waiting or running.
func ErrQueryTimeout() *fault.Error {
	return fault.New("QUERY_TIMEOUT", "The query exceeded its time limit.", true)
}

// ErrResultTooLarge is the public error of a result that does not fit in the response, even cut.
func ErrResultTooLarge() *fault.Error {
	return fault.New("RESULT_TOO_LARGE", "The query result exceeds the response size limit.", false)
}

// ErrHypotheticalIndex is the public error of a hypothetical index that is not one CREATE INDEX.
func ErrHypotheticalIndex() *fault.Error {
	return fault.New("INVALID_ARGUMENT", "Each hypothetical index must be a single CREATE INDEX definition.", false)
}

// ErrStatisticsMissing is the public error of a database whose tables were never analyzed.
func ErrStatisticsMissing() *fault.Error {
	return fault.New("STATISTICS_MISSING", "Statistics are not up-to-date. The database needs to be analyzed first. "+
		"Please run 'ANALYZE;' on your database before using the tuning advisor. "+
		"Without up-to-date statistics, the index recommendations may be inaccurate.", false)
}

// ErrNoAnalyzableQueries is the public error of a workload whose every query failed to be planned. reason is the
// public message of the first failure.
func ErrNoAnalyzableQueries(reason string) *fault.Error {
	return fault.New("NO_ANALYZABLE_QUERIES", "None of the queries could be planned. First reason: "+reason, false)
}
