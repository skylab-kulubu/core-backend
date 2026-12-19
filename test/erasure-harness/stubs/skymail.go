package main

import (
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// skyMailServer answers core's Erasure command as SkyMail does
// (docs/account-erasure-command.md §11): the core-erasure token for SkyMail, the
// command's shape and a receipt that every repeat gets
// back. It keeps the receipts in memory and has nothing of a person to erase;
// SkyMail's own question to core (members resolve) is left out.
type skyMailServer struct {
	tokens *verifier

	mu       sync.Mutex
	receipts map[uuid.UUID]receipt
}

func runSkyMail() {
	issuer := strings.TrimSpace(os.Getenv("SKYMAIL_ISSUER"))
	if issuer == "" {
		log.Fatal("SKYMAIL_ISSUER is required")
	}
	s := &skyMailServer{tokens: newVerifier(issuer, issuer+"/protocol/openid-connect/certs"), receipts: map[uuid.UUID]receipt{}}
	api := http.NewServeMux()
	api.HandleFunc("PUT /v1/account-erasures/{request_id}", s.erase)
	api.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	log.Print("skymail stub listening on :3000")
	log.Fatal(http.ListenAndServe(":3000", accessLog(api)))
}

func (s *skyMailServer) erase(w http.ResponseWriter, r *http.Request) {
	c, err := s.tokens.verify(r.Context(), r.Header.Get("Authorization"))
	switch {
	case errors.Is(err, errKeysUnavailable):
		unavailableProblem(w, "token_keys_unavailable", 30)
		return
	case err != nil:
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		problem(w, http.StatusUnauthorized, "erasure_unauthorized", "Erasure token rejected")
		return
	}
	resource, hasResource := c.ResourceAccess["skymail"]
	if c.AuthorizedParty != "core-erasure" || !contains(c.audiences(), "skymail") || !hasResource || !contains(resource.Roles, "skymail:account:erase") {
		problem(w, http.StatusForbidden, "erasure_forbidden", "Erasure forbidden")
		return
	}
	rawID := r.PathValue("request_id")
	requestID, errPath := uuid.Parse(rawID)
	cmd, ok := parseCommand(r)
	if errPath != nil || requestID.String() != rawID || !ok || cmd.requestID != requestID {
		problem(w, http.StatusBadRequest, "invalid_erasure_command", "Invalid erasure command")
		return
	}
	s.mu.Lock()
	rc, found := s.receipts[requestID]
	if !found {
		rc = receipt{CompletedAt: time.Now(), Counts: map[string]int64{"addresses_released": 0, "actor_columns_replaced": 0}}
		s.receipts[requestID] = rc
	}
	s.mu.Unlock()
	log.Printf("account erasure completed request_id=%s", requestID)
	completed(w, requestID, rc)
}
