package mongodb

import (
	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

// ErrUnsupported is wrapped by the errors of commands a connection can't
// run, such as $search on mongodbtest's in-memory connections.
var ErrUnsupported = backend.ErrUnsupported

// IsDuplicateKey reports whether err is the error of a write that breaks a
// unique index.
func IsDuplicateKey(err error) bool {
	return backend.IsDuplicateKey(err)
}

// IsSearchNotSupported reports whether err says the server can't run Atlas
// Search commands, as MongoDB Community without Atlas Search answers.
func IsSearchNotSupported(err error) bool {
	return backend.IsSearchNotSupported(err)
}

// ErrorCode returns the server's code for err, such as 11000 for a
// duplicate key, or 0.
func ErrorCode(err error) int {
	return backend.Code(err)
}
