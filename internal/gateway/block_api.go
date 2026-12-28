package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"ts-egress/internal/ui"
)

// Use the same canonical form for the confirmation, the saved entry and
// the block list. A noncanonical CIDR can include much more than one client.
func (g *Gateway) handleBlocks(w http.ResponseWriter, r *http.Request) {
	if g.Blocks == nil {
		http.Error(w, "IP blocking unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Pattern == "GET /api/blocks" {
		ips, revision, uncertain := g.Blocks.snapshot()
		w.Header().Set("ETag", `"`+strconv.FormatUint(revision, 10)+`"`)
		json.NewEncoder(w).Encode(map[string]any{
			"ips": ips, "revision": revision, "storageWarning": ui.StorageWarning("IP block change", uncertain),
		})
		return
	}
	tag := r.Header.Get("If-Match")
	if len(tag) >= 2 && strings.HasPrefix(tag, `"`) && strings.HasSuffix(tag, `"`) {
		tag = tag[1 : len(tag)-1]
	}
	revision, err := strconv.ParseUint(tag, 10, 64)
	if r.Pattern != "POST /api/blocks/preview" && (err != nil || len(r.Header.Values("If-Match")) != 1) {
		http.Error(w, "Review the current IP blocks before saving.", http.StatusPreconditionRequired)
		return
	}
	if r.Pattern == "POST /api/blocks/retry" {
		err = g.Blocks.retrySave(revision)
	} else {
		var body struct {
			IP      string `json:"ip"`
			Blocked *bool  `json:"blocked"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		prefix, parseErr := parseBlock(body.IP)
		if parseErr != nil {
			http.Error(w, parseErr.Error(), http.StatusBadRequest)
			return
		}
		if r.Pattern == "POST /api/blocks/preview" {
			json.NewEncoder(w).Encode(map[string]string{"ip": blockLabel(prefix)})
			return
		}
		if body.Blocked == nil || blockLabel(prefix) != body.IP {
			http.Error(w, "Confirm the exact IP address or network before saving.", http.StatusBadRequest)
			return
		}
		err = g.Blocks.set(prefix, *body.Blocked, &revision)
	}
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, errBlocksChanged):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, ErrInvalidBlock):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		ui.StorageError(w, "IP block change", err)
	}
}
