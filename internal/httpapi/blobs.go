package httpapi

import (
	"context"
	"errors"
	"log/slog"

	"caravel/internal/db"
)

// deleteBlobs removes stored files that no database row refers to: because the
// rows were deleted, or because they could not be created after the file had
// been stored. The latter is what happens to an upload whose trip is deleted
// while it is still running.
//
// After a delete, call it only once that has committed. The other order could
// leave a trip that still exists with its documents missing, which is worse
// than a leftover file.
//
// A failure is logged rather than returned: the request itself is already
// decided, and the log line is the only remaining record of the path. For the
// same reason a client that has disconnected does not stop it.
func (s *Server) deleteBlobs(ctx context.Context, paths ...string) {
	ctx = context.WithoutCancel(ctx)
	for _, path := range paths {
		if err := s.Blob.Delete(ctx, path); err != nil {
			slog.Error("could not delete stored file", "path", path, "err", err)
		}
	}
}

// deleteUnsavedBlobs removes files that were stored for a request whose
// transaction then failed with err.
//
// If it was the commit that failed, they stay: the rows may have been written
// all the same, and deleting the files would lose somebody's documents. A
// leftover file is the lesser problem, and the log says where it is.
func (s *Server) deleteUnsavedBlobs(ctx context.Context, err error, paths ...string) {
	if !errors.Is(err, db.ErrCommit) {
		s.deleteBlobs(ctx, paths...)
		return
	}
	for _, path := range paths {
		slog.Warn("commit failed; keeping a stored file that may be unused", "path", path, "err", err)
	}
}
