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

// Package boardservice owns messaging, storage, and board authorization. It has
// no dependency on the filesystem gateway or sandbox runner.
package boardservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/boardconfig"
	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"github.com/MikeLuu99/swarm-fs/internal/identity"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

type Service struct {
	ConfigFile string
	socket     atomic.Pointer[string]
	mu         sync.Mutex
	changed    chan struct{}
	waits      chan struct{}
	calls      chan struct{}
}

func New(configFile string) *Service {
	return &Service{ConfigFile: configFile, changed: make(chan struct{}), waits: make(chan struct{}, 32), calls: make(chan struct{}, 64)}
}

type access struct {
	storage  boardconfig.Config
	actor    board.Actor
	project  string
	revision string
}

func (s *Service) authorize(principal boardrpc.Principal) (access, error) {
	raw, err := os.ReadFile(s.ConfigFile)
	if err != nil {
		return access{}, fmt.Errorf("board policy unavailable")
	}
	// Select only this service's settings and shared identity authority. Filesystem
	// grants, runners, and execution policy do not define messaging access.
	var cfg struct {
		BoardEnabled       *bool
		Board              json.RawMessage
		BoardServiceSocket string
		Users              map[string]identity.User
		Projects           map[string]struct{ Root, RunsRoot, RuntimeRoot, StateRoot string }
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return access{}, fmt.Errorf("board policy unavailable")
	}
	if cfg.BoardEnabled != nil && !*cfg.BoardEnabled {
		return access{}, fmt.Errorf("message board is disabled")
	}
	if len(cfg.Board) == 0 || string(cfg.Board) == "null" {
		return access{}, fmt.Errorf("the message board is not enabled")
	}
	var storage boardconfig.Config
	if err := protocol.Decode(bytes.NewReader(cfg.Board), &storage, protocol.MaxBoardRequestBytes); err != nil {
		return access{}, fmt.Errorf("invalid board configuration")
	}
	socket := cfg.BoardServiceSocket
	if actual := s.socket.Load(); actual != nil {
		socket = *actual
	}
	if socket == "" {
		socket = boardrpc.DefaultSocket
	}
	if err := boardrpc.ValidateSocket(socket); err != nil {
		return access{}, fmt.Errorf("invalid board service socket")
	}
	var roots []string
	for _, p := range cfg.Projects {
		roots = append(roots, p.Root, p.RunsRoot, p.RuntimeRoot, p.StateRoot)
	}
	if err := boardconfig.ValidateRoots(storage, socket, roots); err != nil {
		return access{}, fmt.Errorf("invalid board storage boundary")
	}
	if !identity.Name.MatchString(principal.Project) {
		return access{}, os.ErrPermission
	}
	if _, ok := cfg.Projects[principal.Project]; !ok {
		return access{}, os.ErrPermission
	}
	actor := board.Actor{Name: "local-admin", Kind: "admin"}
	if !principal.Admin {
		key, err := identity.ParsePublicKey(principal.PublicKey)
		if err != nil {
			return access{}, os.ErrPermission
		}
		who, err := identity.Authorize(cfg.Users, principal.User+"+"+principal.Project, key)
		if err != nil {
			return access{}, os.ErrPermission
		}
		actor = board.Actor{Name: who.User, Kind: "identity"}
	}
	revision, _ := json.Marshal(struct {
		Storage boardconfig.Config
		Socket  string
	}{storage, socket})
	return access{storage: storage, actor: actor, project: principal.Project, revision: string(revision)}, nil
}

func (s *Service) signal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Service) notification() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func (s *Service) Handle(ctx context.Context, input boardrpc.Envelope) (protocol.BoardResponse, error) {
	if err := ctx.Err(); err != nil {
		return protocol.BoardResponse{}, err
	}
	request := input.Request
	waiting := request.Action == "wait"
	if (waiting && (request.WaitSeconds < 1 || request.WaitSeconds > 25)) || (!waiting && request.WaitSeconds != 0) {
		return protocol.BoardResponse{}, fmt.Errorf("wait duration must be 1..25 seconds for wait requests only")
	}
	slots := s.calls
	if waiting {
		slots = s.waits
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		return protocol.BoardResponse{}, fmt.Errorf("board service is busy")
	}
	access, err := s.authorize(input.Principal)
	if err != nil {
		return protocol.BoardResponse{}, err
	}
	store, err := board.Open(ctx, access.storage)
	if err != nil {
		if ctx.Err() != nil {
			return protocol.BoardResponse{}, ctx.Err()
		}
		return protocol.BoardResponse{}, fmt.Errorf("board storage unavailable")
	}
	defer func() { _ = store.Close() }()
	if !waiting {
		response, err := store.Handle(ctx, access.project, access.actor, request)
		if err == nil && request.Action == "post" {
			s.signal()
		}
		if err != nil && ctx.Err() != nil {
			return response, ctx.Err()
		}
		if errors.Is(err, board.ErrConflict) {
			return response, err
		}
		if err != nil {
			return response, fmt.Errorf("board request failed; check its fields and retry with the same request ID")
		}
		return response, nil
	}
	request.Action = "messages"
	request.WaitSeconds = 0
	timer := time.NewTimer(time.Duration(input.Request.WaitSeconds) * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		notification := s.notification()
		current, err := s.authorize(input.Principal)
		if err != nil {
			return protocol.BoardResponse{}, err
		}
		if current.revision != access.revision {
			return protocol.BoardResponse{}, fmt.Errorf("board configuration changed; reconnect with a cursor for the current board")
		}
		response, err := store.Handle(ctx, current.project, current.actor, request)
		if err != nil {
			if ctx.Err() != nil {
				return protocol.BoardResponse{}, ctx.Err()
			}
			return protocol.BoardResponse{}, fmt.Errorf("board read failed")
		}
		if len(response.Messages) > 0 {
			return response, nil
		}
		select {
		case <-ctx.Done():
			return protocol.BoardResponse{}, ctx.Err()
		case <-timer.C:
			return response, nil
		case <-ticker.C:
		case <-notification:
		}
	}
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/rpc" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var input boardrpc.Envelope
	var response protocol.BoardResponse
	if err := protocol.Decode(http.MaxBytesReader(w, r.Body, boardrpc.MaxEnvelopeBytes+1), &input, boardrpc.MaxEnvelopeBytes); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		response.Error = "invalid bounded board service request"
	} else {
		result, err := s.Handle(ctx, input)
		response = result
		if err != nil {
			response.Error = err.Error()
			w.WriteHeader(http.StatusBadRequest)
		}
	}
	_ = json.NewEncoder(w).Encode(response)
}
