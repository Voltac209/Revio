package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Voltac209/Revio/internal/store"
	"github.com/Voltac209/Revio/internal/webhook"
)

// maxWebhookBody is the largest body we accept: GitHub's own limit (25 MB).
const maxWebhookBody = 25 << 20

// handleGitHubWebhook receives a webhook from GitHub: it checks the call is
// genuine, saves it once, queues a review if needed, and replies quickly.
// The slow review work happens later, in a worker.
func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	// Read the exact bytes GitHub sent. The signature is over these bytes,
	// so we must check it before parsing anything.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not read body"})
		return
	}

	if err := webhook.VerifySignature(s.webhookSecret, body, r.Header.Get("X-Hub-Signature-256")); err != nil {
		s.log.WarnContext(r.Context(), "webhook rejected", "reason", err)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}

	deliveryID := r.Header.Get("X-GitHub-Delivery")
	eventType := r.Header.Get("X-GitHub-Event")
	if deliveryID == "" || eventType == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing X-GitHub-Delivery or X-GitHub-Event header"})
		return
	}
	log := s.log.With("delivery_id", deliveryID, "event", eventType)

	payload, err := webhook.Parse(eventType, body)
	if err != nil {
		log.WarnContext(r.Context(), "webhook payload rejected", "err", err)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid payload"})
		return
	}

	var job *store.NewJob
	if rr := payload.Review; rr != nil {
		job = &store.NewJob{
			InstallationID: rr.InstallationID,
			RepoID:         rr.RepoID,
			RepoFullName:   rr.RepoFullName,
			PRNumber:       rr.PRNumber,
			HeadSHA:        rr.HeadSHA,
			UpdatedAt:      rr.UpdatedAt,
		}
	}

	// Don't let a slow database hold GitHub's request open (GitHub gives up after 10s).
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	saved, err := s.store.SaveEvent(ctx, store.Event{
		DeliveryID: deliveryID,
		Type:       eventType,
		Action:     payload.Action,
		Payload:    body,
	}, job)
	if err != nil {
		log.ErrorContext(ctx, "saving webhook failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save event"})
		return
	}
	if !saved {
		log.InfoContext(ctx, "duplicate webhook ignored")
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}

	log.InfoContext(ctx, "webhook saved", "action", payload.Action, "review_requested", job != nil)
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "review_requested": job != nil})
}
