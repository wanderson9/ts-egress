package ui

import (
	"errors"
	"log/slog"
	"net/http"

	"ts-egress/internal/statefile"
)

// StorageWarning is also returned on later status reads so a lost response
// or page refresh cannot hide a problem with an applied change.
func StorageWarning(subject string, uncertain bool) string {
	if !uncertain {
		return ""
	}
	return subject + " applied, but the change may not survive a restart. Check storage and save again."
}

// StorageError keeps paths and OS errors in the server log. A change that
// already took effect must not be retried against the old revision.
func StorageError(w http.ResponseWriter, subject string, err error) {
	slog.Error("save gateway state", "subject", subject, "error", err)
	if errors.Is(err, statefile.ErrDurability) {
		w.Header().Set("X-TS-Egress-Applied", "1")
		http.Error(w, StorageWarning(subject, true), http.StatusInternalServerError)
		return
	}
	http.Error(w, subject+" could not be saved. Check storage and try again.", http.StatusInternalServerError)
}
