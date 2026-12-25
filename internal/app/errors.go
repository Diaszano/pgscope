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
