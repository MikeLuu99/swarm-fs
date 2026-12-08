/*
 * JuiceFS, Copyright 2026 Juicedata, Inc.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

// Package admin serves the loopback-only management API and static Astro UI.
package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"

	"golang.org/x/crypto/ssh"
)

type Options struct {
	Address, ConfigFile, AssetsDir, GatewayAddress string
	Publish                                        func(context.Context, []byte) (bool, error)
	Board                                          func(context.Context, boardrpc.AdminRequest) (protocol.BoardResponse, error)
}

type Policy struct {
	Users    map[string]gateway.User
	Projects map[string]map[string][]sandbox.Grant
}

type Event struct {
	Time    time.Time
	Action  string
	Summary string
}

type Snapshot struct {
	Revision          string
	Policy            Policy
	Fingerprints      map[string][]string
	MaxSessionSeconds int
	MaxConnections    int
	GatewayAddress    string
	Activity          []Event
	Delivery          string
	BoardEnabled      bool
}

type Server struct {
	o                Options
	code             string
	mu               sync.Mutex
	policyMu         sync.Mutex // Serialize policy saves and delivery, independently of login/state.
	sessions         map[string]time.Time
	events           []Event
	deliveryRevision string
	delivered        bool
	files            http.Handler
}

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func New(o Options) (*Server, error) {
	host, _, err := net.SplitHostPort(o.Address)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("dashboard must listen on a loopback IP address")
	}
	if _, err := gateway.ReadConfig(o.ConfigFile); err != nil {
		return nil, fmt.Errorf("cannot load gateway policy: %w", err)
	}
	info, err := os.Stat(filepath.Join(o.AssetsDir, "index.html"))
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("dashboard assets are missing; run make dashboard-build or pass --assets PATH")
	}
	code, err := secret()
	if err != nil {
		return nil, err
	}
	return &Server{o: o, code: code, sessions: make(map[string]time.Time), files: http.FileServer(http.Dir(o.AssetsDir))}, nil
}

// LoginCode is only for the local operator's terminal, never an HTTP response.
func (s *Server) LoginCode() string { return s.code }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	if r.Host != s.o.Address || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+s.o.Address) {
		fail(w, http.StatusForbidden, "Request origin is not allowed.")
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fail(w, http.StatusMethodNotAllowed, "Method is not allowed.")
			return
		}
		if r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/_astro/") && r.URL.Path != "/favicon.svg" {
			http.NotFound(w, r)
			return
		}
		s.files.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodGet && (r.Header.Get("Origin") != "http://"+s.o.Address || r.Header.Get("X-Anton-Admin") != "1") {
		fail(w, http.StatusForbidden, "Use the local dashboard to change policy.")
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/login" {
		s.login(w, r)
		return
	}
	s.mu.Lock()
	cookie, err := r.Cookie("anton_admin")
	authorized := err == nil && s.sessions[cookie.Value].After(time.Now())
	s.mu.Unlock()
	if !authorized {
		fail(w, http.StatusUnauthorized, "Sign in with the access code from your Swarm terminal.")
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/logout":
		s.mu.Lock()
		delete(s.sessions, cookie.Value)
		s.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "anton_admin", Path: "/api", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		writeJSON(w, map[string]bool{"OK": true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/state":
		cfg, data, err := s.read()
		if err != nil {
			fail(w, http.StatusInternalServerError, "Cannot read gateway policy. Check the local configuration.")
			return
		}
		writeJSON(w, s.snapshot(cfg, data))
	case r.Method == http.MethodPut && r.URL.Path == "/api/policy":
		s.update(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/check":
		s.check(w, r)
	case (r.Method == http.MethodGet || r.Method == http.MethodPost) && r.URL.Path == "/api/board":
		s.board(w, r)
	default:
		fail(w, http.StatusNotFound, "Unknown API endpoint or method.")
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var body struct{ Code string }
	if !decode(w, r, &body) {
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Code), []byte(s.code)) != 1 {
		fail(w, http.StatusUnauthorized, "That access code is not valid. Check your Swarm terminal.")
		return
	}
	id, err := secret()
	if err != nil {
		fail(w, http.StatusInternalServerError, "Cannot create an admin session.")
		return
	}
	s.mu.Lock()
	for key, expires := range s.sessions {
		if !expires.After(time.Now()) {
			delete(s.sessions, key)
		}
	}
	s.sessions[id] = time.Now().Add(8 * time.Hour)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "anton_admin", Value: id, Path: "/api", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 8 * 3600})
	writeJSON(w, map[string]bool{"OK": true})
}

func (s *Server) read() (*gateway.Config, []byte, error) {
	data, err := os.ReadFile(s.o.ConfigFile)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := gateway.DecodeConfig(data)
	return cfg, data, err
}

func (s *Server) snapshot(cfg *gateway.Config, data []byte) Snapshot {
	p := Policy{Users: cfg.Users, Projects: make(map[string]map[string][]sandbox.Grant)}
	for name, project := range cfg.Projects {
		p.Projects[name] = project.Roles
	}
	fingerprints := make(map[string][]string)
	for name, user := range cfg.Users {
		for _, line := range user.PublicKeys {
			key, err := gateway.ParsePublicKey(line)
			if err == nil {
				fingerprints[name] = append(fingerprints[name], ssh.FingerprintSHA256(key))
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	events := append([]Event{}, s.events...)
	delivery := "unverified"
	if s.o.Publish == nil {
		delivery = "standalone"
	} else if s.deliveryRevision == revision(data) {
		delivery = "pending"
		if s.delivered {
			delivery = "delivered"
		}
	}
	return Snapshot{Revision: revision(data), Policy: p, Fingerprints: fingerprints, MaxSessionSeconds: cfg.MaxSessionSeconds, MaxConnections: cfg.MaxConnections, GatewayAddress: s.o.GatewayAddress, Activity: events, Delivery: delivery, BoardEnabled: (cfg.BoardEnabled == nil || *cfg.BoardEnabled) && (cfg.Board != nil || cfg.BoardServiceSocket != "")}
}

func (s *Server) board(w http.ResponseWriter, r *http.Request) {
	var input boardrpc.AdminRequest
	if r.Method == http.MethodGet {
		input.Project = r.URL.Query().Get("project")
		input.Request = protocol.BoardRequest{Action: "state", Channel: r.URL.Query().Get("channel"), Limit: 100}
		for key, target := range map[string]*int64{"after": &input.Request.After, "thread": &input.Request.Thread} {
			if value := r.URL.Query().Get(key); value != "" {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil || n < 0 {
					fail(w, 400, "Invalid board cursor or thread.")
					return
				}
				*target = n
			}
		}
		input.Request.RootsOnly = input.Request.Thread == 0
	} else {
		if !decode(w, r, &input) {
			return
		}
		if input.Request.Action != "post" && input.Request.Action != "create-channel" {
			fail(w, 400, "Use post or create-channel.")
			return
		}
	}
	cfg, _, err := s.read()
	if err != nil {
		fail(w, 500, "Cannot read board policy.")
		return
	}
	if _, ok := cfg.Projects[input.Project]; !ok {
		fail(w, 404, "Project not found.")
		return
	}
	if cfg.BoardEnabled != nil && !*cfg.BoardEnabled {
		fail(w, 503, "The message board is disabled.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var response protocol.BoardResponse
	if s.o.Board != nil {
		response, err = s.o.Board(ctx, input)
	} else if cfg.Board != nil || cfg.BoardServiceSocket != "" {
		response, err = boardrpc.Admin(ctx, s.o.ConfigFile, input)
	} else {
		fail(w, 503, "The message board is not enabled. Start or upgrade the local worker with swarm-fs host up.")
		return
	}
	if err != nil {
		fail(w, 503, "Board request failed. Check its fields and confirm the worker is upgraded and board storage is available.")
		return
	}
	writeJSON(w, response)
}

func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Revision string
		Policy   Policy
	}
	if !decode(w, r, &body) {
		return
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	cfg, old, err := s.read()
	if err != nil {
		fail(w, http.StatusInternalServerError, "Cannot read the current policy.")
		return
	}
	if body.Revision != revision(old) {
		fail(w, http.StatusConflict, "Policy changed in another session. Reload before saving.")
		return
	}
	if len(body.Policy.Projects) != len(cfg.Projects) {
		fail(w, http.StatusBadRequest, "Manage existing projects here; provision project storage with the CLI.")
		return
	}
	cfg.Users = body.Policy.Users
	for name, roles := range body.Policy.Projects {
		project, ok := cfg.Projects[name]
		if !ok {
			fail(w, http.StatusBadRequest, "Project does not exist.")
			return
		}
		project.Roles = roles
		cfg.Projects[name] = project
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		fail(w, http.StatusInternalServerError, "Cannot encode policy.")
		return
	}
	data = append(data, '\n')
	if _, err := gateway.DecodeConfig(data); err != nil {
		fail(w, http.StatusBadRequest, "Invalid policy: "+err.Error())
		return
	}
	if err := validateGrants(cfg); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	current, err := os.ReadFile(s.o.ConfigFile)
	if err != nil || revision(current) != body.Revision {
		fail(w, http.StatusConflict, "Policy changed while saving. Reload before trying again.")
		return
	}
	if err := atomicWrite(s.o.ConfigFile, data); err != nil {
		fail(w, http.StatusInternalServerError, "Could not save policy; check local file permissions.")
		return
	}
	s.mu.Lock()
	s.deliveryRevision, s.delivered = revision(data), false
	s.mu.Unlock()
	applied := false
	message := "Policy saved. The gateway must read this file to enforce it."
	if s.o.Publish != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		var publishErr error
		applied, publishErr = s.o.Publish(ctx, data)
		if applied {
			message = "Policy saved and delivered to the gateway. Affected sessions are revoked within 2 seconds."
		} else if publishErr != nil {
			message = "Policy saved locally, but delivery is unconfirmed. Run swarm-fs host up to start or upgrade the worker, then retry delivery. This may disconnect existing mounts."
		} else {
			message = "Policy saved locally. Start the local worker to enforce it."
		}
	}
	s.mu.Lock()
	s.delivered = applied
	s.events = append([]Event{{Time: time.Now().UTC(), Action: "Policy saved", Summary: fmt.Sprintf("%d identities · %d projects", len(cfg.Users), len(cfg.Projects))}}, s.events...)
	if len(s.events) > 30 {
		s.events = s.events[:30]
	}
	s.mu.Unlock()
	writeJSON(w, struct {
		State   Snapshot
		Applied bool
		Message string
	}{s.snapshot(cfg, data), applied, message})
}

func (s *Server) check(w http.ResponseWriter, r *http.Request) {
	var body struct{ User, Project, Path, Operation string }
	if !decode(w, r, &body) {
		return
	}
	if !path.IsAbs(body.Path) || path.Clean(body.Path) != body.Path || (body.Operation != "read" && body.Operation != "write") {
		fail(w, http.StatusBadRequest, "Use a clean absolute mounted path and read or write.")
		return
	}
	cfg, _, err := s.read()
	if err != nil {
		fail(w, http.StatusInternalServerError, "Cannot load policy.")
		return
	}
	roles := cfg.Users[body.User].Projects[body.Project]
	allowed := false
	reason := "No directory grant permits this operation."
	if len(roles) == 0 {
		reason = "This identity has no membership in the selected project."
	} else if body.Path == "/" && body.Operation == "read" {
		allowed, reason = true, "Project members can list the read-only mount root."
	} else if cfg.Projects[body.Project].StateRoot != "" && beneath("/state", body.Path) {
		allowed, reason = true, "Private persistent state for this authenticated identity."
	} else {
		for _, role := range roles {
			for _, g := range cfg.Projects[body.Project].Roles[role] {
				if !beneath("/project", g.Target) {
					continue
				}
				target := strings.TrimPrefix(g.Target, "/project")
				if target == "" {
					target = "/"
				}
				if beneath(target, body.Path) && (body.Operation == "read" || g.Writable) {
					allowed, reason = true, "Permitted by role "+role+"."
				} else if body.Operation == "read" && beneath(body.Path, target) {
					allowed, reason = true, "Visible parent of a granted directory; listing only."
				}
			}
		}
	}
	writeJSON(w, struct {
		Allowed bool
		Reason  string
		Note    string
	}{allowed, reason, "Policy preview only. The worker also checks directory existence, symlinks, and sandbox boundaries."})
}

func validateGrants(cfg *gateway.Config) error {
	for name, project := range cfg.Projects {
		for role, grants := range project.Roles {
			if !namePattern.MatchString(role) {
				return fmt.Errorf("project %s: role names must contain letters, numbers, underscores, or hyphens", name)
			}
			for _, g := range grants {
				if g.Path == "." || g.Path == ".." || path.IsAbs(g.Path) || path.Clean(g.Path) != g.Path || strings.HasPrefix(g.Path, "../") || strings.ContainsAny(g.Path+g.Target, "\x00\\") {
					return fmt.Errorf("role %s: source must be a clean project-relative subdirectory", role)
				}
				if path.Clean(g.Target) != g.Target || (!beneath("/project", g.Target) && !beneath("/memory", g.Target) && !beneath("/inputs", g.Target)) || (g.Writable && !beneath("/project", g.Target)) {
					return fmt.Errorf("role %s: use /project targets for writable grants; /memory and /inputs are read-only", role)
				}
				if project.StateRoot != "" && (beneath("/project/state", g.Target) || beneath(g.Target, "/project/state")) {
					return fmt.Errorf("role %s: target overlaps private agent state", role)
				}
				source := path.Join(project.Root, g.Path)
				if beneath(source, project.RunsRoot) || beneath(project.RunsRoot, source) {
					return fmt.Errorf("role %s: grants cannot expose private run storage", role)
				}
			}
			if err := nonoverlapping(grants); err != nil {
				return fmt.Errorf("role %s: %w", role, err)
			}
		}
		for user, identity := range cfg.Users {
			var grants []sandbox.Grant
			for _, role := range identity.Projects[name] {
				grants = append(grants, project.Roles[role]...)
			}
			if err := nonoverlapping(grants); err != nil {
				return fmt.Errorf("identity %s in %s: assigned roles overlap; combine their permissions into one role", user, name)
			}
		}
	}
	return nil
}

func nonoverlapping(grants []sandbox.Grant) error {
	for i, g := range grants {
		for _, prior := range grants[:i] {
			if prior != g && (beneath(prior.Target, g.Target) || beneath(g.Target, prior.Target) || beneath(prior.Path, g.Path) || beneath(g.Path, prior.Path)) {
				return fmt.Errorf("directory grants must not overlap")
			}
		}
	}
	return nil
}

func beneath(parent, child string) bool {
	return parent == child || (parent == "/" && strings.HasPrefix(child, "/")) || strings.HasPrefix(child, parent+"/")
}

func atomicWrite(file string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(file), ".anton-policy-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

func revision(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func secret() (string, error) {
	data := make([]byte, 32)
	_, err := rand.Read(data)
	return base64.RawURLEncoding.EncodeToString(data), err
}

// CONTRACT: encoding/json.Decoder.Decode fills the destination pointer supplied by each handler.
func decode(w http.ResponseWriter, r *http.Request, value any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "Send application/json.")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		fail(w, http.StatusBadRequest, "Invalid request body or unsupported fields.")
		return false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		fail(w, http.StatusBadRequest, "Send one JSON object.")
		return false
	}
	return true
}

// CONTRACT: encoding/json.Encoder.Encode accepts each handler's response type.
func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"Error": message})
}
