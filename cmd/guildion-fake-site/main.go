// Command guildion-fake-site is a stand-in for a guild site's sync API, for
// trying the sync app before (or without) the real web app. It implements
// docs/API.md: one guild, one link code, one token, uploads kept in memory.
//
//	guildion-fake-site --guild "Test Guild" --realm Testrealm
//	guildion-sync link --site http://127.0.0.1:8787 --code TEST-CODE
//
// It is a development tool, not part of the release archives.
package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
)

type server struct {
	guild, realm, code, token string
	fail                      int

	mu   sync.Mutex
	seen map[string]bool // kind|id|data already accepted
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8787", "address to listen on")
	s := &server{seen: map[string]bool{}}
	flag.StringVar(&s.guild, "guild", "Test Guild", "in-game guild name the site belongs to")
	flag.StringVar(&s.realm, "realm", "Testrealm", "in-game realm (\"\" = none, as a WoW: Forever site: any realm is taken)")
	flag.StringVar(&s.code, "code", "TEST-CODE", "the one-time link code (reusable here)")
	flag.IntVar(&s.fail, "fail", 0, "answer every upload with this HTTP status (401, 403, 422, 429, 500) instead of accepting it")
	flag.Parse()

	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		log.Fatal(err)
	}
	s.token = "fake_" + hex.EncodeToString(raw)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sync/link", s.link)
	mux.HandleFunc("POST /api/sync/upload", s.upload)
	log.Printf("fake guild site for %q (%s) on http://%s - link code %s", s.guild, s.realm, *addr, s.code)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func refuse(w http.ResponseWriter, status int, code, msg string) {
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	answer(w, status, map[string]any{"success": false, "error": msg, "code": code})
}

func (s *server) link(w http.ResponseWriter, r *http.Request) {
	var req struct{ Code, Label string }
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil || req.Code != s.code {
		refuse(w, http.StatusBadRequest, "invalid_code", "That code is not valid or has expired.")
		return
	}
	log.Printf("linked a sync app labelled %q", req.Label)
	answer(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
		"token": s.token,
		"guild": map[string]string{"name": s.guild, "realm": s.realm, "slug": "fake", "siteUrl": "http://" + r.Host},
	}})
}

func (s *server) upload(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		refuse(w, http.StatusUnauthorized, "unauthorized", "This sync app is not linked (any more).")
		return
	}
	var req struct{ ID, Kind, Guild, Realm, Data string }
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		refuse(w, http.StatusBadRequest, "bad_request", "The request could not be read.")
		return
	}
	if s.fail != 0 {
		refuse(w, s.fail, fmt.Sprintf("fake_%d", s.fail), fmt.Sprintf("The fake site was started with --fail %d.", s.fail))
		return
	}
	if !strings.EqualFold(req.Guild, s.guild) || (s.realm != "" && !strings.EqualFold(req.Realm, s.realm)) {
		refuse(w, http.StatusUnprocessableEntity, "guild_mismatch", "This export belongs to another guild.")
		return
	}
	payload, ok := strings.CutPrefix(req.Data, "GM1:")
	if _, err := base64.StdEncoding.DecodeString(payload); !ok || err != nil {
		refuse(w, http.StatusUnprocessableEntity, "invalid_data", "The export could not be decoded.")
		return
	}
	key := req.Kind + "|" + req.ID + "|" + req.Data
	s.mu.Lock()
	dup := s.seen[key]
	s.seen[key] = true
	s.mu.Unlock()
	status := "accepted"
	if dup {
		status = "duplicate"
	}
	// Never log the data itself: it holds character names.
	log.Printf("upload %s %s: %d bytes -> %s", req.Kind, req.ID, len(req.Data), status)
	answer(w, http.StatusOK, map[string]any{"success": true, "data": map[string]string{"status": status}})
}
