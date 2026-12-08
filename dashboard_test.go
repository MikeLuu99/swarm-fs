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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/admin"
	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/boardservice"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
)

type adminFixture struct {
	gateway *gatewayFixture
	server  *httptest.Server
	admin   *admin.Server
	cookie  *http.Cookie
}

func newAdminFixture(t *testing.T, publish func(context.Context, []byte) (bool, error)) *adminFixture {
	t.Helper()
	g := newGatewayFixture(t)
	g.startBoard(t)
	assets := t.TempDir()
	if err := os.WriteFile(filepath.Join(assets, "index.html"), []byte("<html>Anton</html>"), 0600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(nil)
	s, err := admin.New(admin.Options{Address: ts.Listener.Addr().String(), ConfigFile: g.configFile, AssetsDir: assets, GatewayAddress: "127.0.0.1:2223", Publish: publish})
	if err != nil {
		ts.Close()
		t.Fatal(err)
	}
	ts.Config.Handler = s
	ts.Start()
	t.Cleanup(ts.Close)
	f := &adminFixture{gateway: g, server: ts, admin: s}
	response := f.request(t, "POST", "/api/login", map[string]string{"Code": s.LoginCode()})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 || len(response.Cookies()) != 1 {
		t.Fatal("admin login did not create a session")
	}
	f.cookie = response.Cookies()[0]
	return f
}

// CONTRACT: encoding/json.Marshal accepts endpoint-specific request bodies, including malformed test fixtures.
func (f *adminFixture) request(t *testing.T, method, endpoint string, body any) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequest(method, f.server.URL+endpoint, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Origin", f.server.URL)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Anton-Admin", "1")
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	response, err := f.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func (f *adminFixture) state(t *testing.T) admin.Snapshot {
	t.Helper()
	response := f.request(t, "GET", "/api/state", nil)
	defer func() { _ = response.Body.Close() }()
	var state admin.Snapshot
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&state) != nil {
		t.Fatal("could not read admin state")
	}
	return state
}

func TestDashboardAuthenticationAndOrigin(t *testing.T) {
	f := newAdminFixture(t, nil)
	if !f.cookie.HttpOnly || f.cookie.SameSite != http.SameSiteStrictMode || f.cookie.MaxAge != 8*3600 {
		t.Fatal("admin session cookie lacks expected restrictions")
	}
	for _, test := range []struct {
		name, method, endpoint string
		change                 func(*http.Request)
		status                 int
	}{
		{"unauthenticated read", "GET", "/api/state", func(r *http.Request) { r.Header.Del("Cookie") }, 401},
		{"cross origin", "GET", "/api/state", func(r *http.Request) { r.Header.Set("Origin", "https://attacker.example") }, 403},
		{"host rebinding", "GET", "/api/state", func(r *http.Request) { r.Host = "attacker.example" }, 403},
		{"missing origin", "POST", "/api/logout", func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"missing request header", "POST", "/api/logout", func(r *http.Request) { r.Header.Del("X-Anton-Admin") }, 403},
		{"bad code", "POST", "/api/login", func(r *http.Request) {}, 401},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := http.NewRequest(test.method, f.server.URL+test.endpoint, strings.NewReader(`{"Code":"not-the-code"}`))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Origin", f.server.URL)
			r.Header.Set("X-Anton-Admin", "1")
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(f.cookie)
			test.change(r)
			response, err := f.server.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != test.status {
				t.Fatalf("got %d, want %d", response.StatusCode, test.status)
			}
		})
	}
	response := f.request(t, "POST", "/api/logout", map[string]string{})
	_ = response.Body.Close()
	response = f.request(t, "GET", "/api/state", nil)
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 401 {
		t.Fatal("logged-out session remained valid")
	}
	if _, err := admin.New(admin.Options{Address: "0.0.0.0:8787"}); err == nil {
		t.Fatal("dashboard accepted a public listener")
	}
}

func TestDashboardCommandRejectsPublicHosting(t *testing.T) {
	for _, args := range [][]string{{"--listen", "0.0.0.0:8787"}, {"--listen", "example.com:8787"}, {"unexpected"}} {
		if err := dashboardCommand(t.Context(), args); err == nil {
			t.Fatal("dashboard accepted an unsafe or invalid command")
		}
	}
}

func TestDashboardStateRedactsInfrastructure(t *testing.T) {
	f := newAdminFixture(t, nil)
	response := f.request(t, "GET", "/api/state", nil)
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"HostKeyFile", "WorkerExecutable", "RuntimeRoot", "CgroupParent", "META_PASSWORD", f.gateway.dir, f.admin.LoginCode()} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Fatalf("admin state exposed %s", forbidden)
		}
	}
	if !bytes.Contains(data, []byte("SHA256:")) || !bytes.Contains(data, []byte("frontend")) {
		t.Fatal("state omitted policy or public-key fingerprints")
	}
}

func TestDashboardRequestCannotEditInfrastructure(t *testing.T) {
	f := newAdminFixture(t, nil)
	state := f.state(t)
	response := f.request(t, "PUT", "/api/policy", map[string]any{"Revision": state.Revision, "Policy": state.Policy, "HostKeyFile": "/tmp/attacker"})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 400 {
		t.Fatal("unsupported infrastructure fields were accepted")
	}
	response = f.request(t, "POST", "/api/check", map[string]string{"User": "alice", "Project": "acme", "Path": "/frontend/../backend", "Operation": "read"})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 400 {
		t.Fatal("access preview accepted path traversal")
	}
}

func TestDashboardPolicyValidation(t *testing.T) {
	for _, test := range []string{"root grant", "parent traversal", "host path", "unclean target", "writable memory", "private runs", "overlapping roles", "unknown role", "empty keys", "unknown project", "role name"} {
		t.Run(test, func(t *testing.T) {
			f := newAdminFixture(t, nil)
			state := f.state(t)
			grants := state.Policy.Projects["acme"]["frontend"]
			user := state.Policy.Users["alice"]
			switch test {
			case "root grant":
				grants[0].Path = "."
			case "parent traversal":
				grants[0].Path = "../private"
			case "host path":
				grants[0].Path = "/etc"
			case "unclean target":
				grants[0].Target = "/project/../private"
			case "writable memory":
				grants[0].Target = "/memory"
			case "private runs":
				p := f.gateway.config.Projects["acme"]
				p.RunsRoot = filepath.Join(p.Root, "runs")
				f.gateway.config.Projects["acme"] = p
				f.gateway.save(t)
				state = f.state(t)
				grants = state.Policy.Projects["acme"]["frontend"]
				grants[0].Path = "runs"
			case "overlapping roles":
				user.Projects["acme"] = []string{"frontend", "backend"}
			case "unknown role":
				user.Projects["acme"] = []string{"super-admin"}
			case "empty keys":
				user.PublicKeys = nil
			case "unknown project":
				state.Policy.Projects["other"] = map[string][]sandbox.Grant{}
			case "role name":
				state.Policy.Projects["acme"]["bad role"] = nil
			}
			state.Policy.Projects["acme"]["frontend"] = grants
			state.Policy.Users["alice"] = user
			before, _ := os.ReadFile(f.gateway.configFile)
			response := f.request(t, "PUT", "/api/policy", map[string]any{"Revision": state.Revision, "Policy": state.Policy})
			defer func() { _ = response.Body.Close() }()
			after, _ := os.ReadFile(f.gateway.configFile)
			if response.StatusCode != 400 || !bytes.Equal(before, after) {
				t.Fatalf("invalid change saved: status %d", response.StatusCode)
			}
		})
	}
}

func TestDashboardSaveAndConcurrentRevision(t *testing.T) {
	var published []byte
	f := newAdminFixture(t, func(_ context.Context, data []byte) (bool, error) {
		published = append([]byte{}, data...)
		return true, nil
	})
	state := f.state(t)
	before := f.gateway.config
	user := state.Policy.Users["bob"]
	user.Projects["acme"] = []string{"frontend"}
	state.Policy.Users["bob"] = user
	response := f.request(t, "PUT", "/api/policy", map[string]any{"Revision": state.Revision, "Policy": state.Policy})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 || len(published) == 0 {
		t.Fatal("valid policy was not saved and delivered")
	}
	after, err := gateway.ReadConfig(f.gateway.configFile)
	if err != nil {
		t.Fatal(err)
	}
	if after.HostKeyFile != before.HostKeyFile || after.WorkerExecutable != before.WorkerExecutable || after.Projects["acme"].Root != before.Projects["acme"].Root || after.Projects["acme"].Limits != before.Projects["acme"].Limits || after.Runner != before.Runner {
		t.Fatal("admin edit changed trusted infrastructure")
	}
	if info, err := os.Stat(f.gateway.configFile); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("saved policy is not private")
	}
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	state = f.state(t)
	competing := state.Policy.Users["bob"]
	competing.Projects["acme"] = []string{"backend"}
	state.Policy.Users["bob"] = competing
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response := f.request(t, "PUT", "/api/policy", map[string]any{"Revision": state.Revision, "Policy": state.Policy})
			_ = response.Body.Close()
			statuses <- response.StatusCode
		}()
	}
	wg.Wait()
	close(statuses)
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("competing clients did not receive one success and one conflict: %v", counts)
	}
	f.gateway.config.MaxSessionSeconds++
	f.gateway.save(t)
	response = f.request(t, "PUT", "/api/policy", map[string]any{"Revision": state.Revision, "Policy": state.Policy})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 409 {
		t.Fatal("stale browser overwrote an external policy edit")
	}
}

func TestDashboardDeliveryFailureIsExplicit(t *testing.T) {
	f := newAdminFixture(t, func(context.Context, []byte) (bool, error) {
		return false, fmt.Errorf("private worker error must not be exposed")
	})
	state := f.state(t)
	delete(state.Policy.Users, "bob")
	response := f.request(t, "PUT", "/api/policy", map[string]any{"Revision": state.Revision, "Policy": state.Policy})
	defer func() { _ = response.Body.Close() }()
	var result struct {
		Applied bool
		Message string
		State   admin.Snapshot
	}
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&result) != nil || result.Applied || result.State.Delivery != "pending" || !strings.Contains(result.Message, "saved locally") || strings.Contains(result.Message, "private worker error") {
		t.Fatal("unconfirmed delivery was reported as applied or exposed details")
	}
	if _, exists := result.State.Policy.Users["bob"]; exists {
		t.Fatal("valid saved change was lost when delivery failed")
	}
	if f.state(t).Delivery != "pending" {
		t.Fatal("pending delivery warning disappeared on reload")
	}
}

func TestDashboardAccessPreview(t *testing.T) {
	f := newAdminFixture(t, nil)
	for _, test := range []struct {
		user, directory, operation string
		allowed                    bool
	}{
		{"alice", "/frontend/src", "write", true}, {"alice", "/backend", "read", false},
		{"bob", "/frontend/file", "write", false}, {"bob", "/frontend/file", "read", true},
		{"bob", "/backend/file", "write", true}, {"alice", "/", "write", false},
		{"alice", "/", "read", true}, {"unknown", "/frontend", "read", false},
	} {
		response := f.request(t, "POST", "/api/check", map[string]string{"User": test.user, "Project": "acme", "Path": test.directory, "Operation": test.operation})
		var result struct{ Allowed bool }
		err := json.NewDecoder(response.Body).Decode(&result)
		_ = response.Body.Close()
		if response.StatusCode != 200 || err != nil || result.Allowed != test.allowed {
			t.Fatalf("wrong preview for %+v", test)
		}
	}
}

func TestDashboardPolicyRevokesGatewaySession(t *testing.T) {
	f := newAdminFixture(t, nil)
	f.gateway.start(t)
	client, err := f.gateway.dial("alice", f.gateway.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	done := make(chan error, 1)
	go func() { done <- client.Wait() }()
	state := f.state(t)
	delete(state.Policy.Users, "alice")
	response := f.request(t, "PUT", "/api/policy", map[string]any{"Revision": state.Revision, "Policy": state.Policy})
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("valid identity removal rejected")
	}
	select {
	case err := <-done:
		t.Logf("connection ended after revocation: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("removed identity retained its gateway connection")
	}
	if client, err := f.gateway.dial("alice", f.gateway.alice); err == nil {
		_ = client.Close()
		t.Fatal("removed key could still authenticate")
	}
}

func TestDashboardBoardScopeAndVerifiedAuthor(t *testing.T) {
	f := newAdminFixture(t, nil)
	f.gateway.config.Board = &board.Config{Directory: filepath.Join(f.gateway.dir, "boards"), Namespace: "test-fs"}
	f.gateway.save(t)
	input := board.AdminRequest{Project: "acme", Request: board.Request{Action: "post", Channel: "general", Body: "Planner task", RequestID: "admin-1"}}
	response := f.request(t, "POST", "/api/board", input)
	var posted board.Response
	if err := json.NewDecoder(response.Body).Decode(&posted); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 200 || posted.Message == nil || posted.Message.Author != "local-admin" || posted.Message.AuthorKind != "admin" {
		t.Fatalf("wrong actor: %+v", posted)
	}
	response = f.request(t, "POST", "/api/board", input)
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("safe replay rejected")
	}
	response = f.request(t, "GET", "/api/board?project=unknown", nil)
	_ = response.Body.Close()
	if response.StatusCode != 404 {
		t.Fatalf("unknown project status %d", response.StatusCode)
	}
	response = f.request(t, "POST", "/api/board", map[string]any{"Project": "acme", "Request": map[string]any{"Action": "post", "Author": "alice"}})
	_ = response.Body.Close()
	if response.StatusCode != 400 {
		t.Fatal("forged author accepted")
	}
	f.cookie = nil
	response = f.request(t, "GET", "/api/board?project=acme", nil)
	_ = response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatal("unauthenticated board read permitted")
	}
}

func TestDashboardResponsiveDuringPolicyDelivery(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	f := newAdminFixture(t, func(ctx context.Context, _ []byte) (bool, error) {
		close(entered)
		select {
		case <-release:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	})
	f.server.Client().Timeout = 2 * time.Second
	state := f.state(t)
	delete(state.Policy.Users, "bob")
	data, err := json.Marshal(map[string]any{"Revision": state.Revision, "Policy": state.Policy})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("PUT", f.server.URL+"/api/policy", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", f.server.URL)
	req.Header.Set("X-Anton-Admin", "1")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(f.cookie)
	type result struct {
		status int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		response, err := f.server.Client().Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		_ = response.Body.Close()
		done <- result{status: response.StatusCode}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("delivery did not start")
	}
	pending := f.state(t)
	if pending.Delivery != "pending" || pending.Revision == state.Revision {
		t.Fatal("pending policy not readable during delivery")
	}
	response := f.request(t, "POST", "/api/login", map[string]string{"Code": f.admin.LoginCode()})
	_ = response.Body.Close()
	if response.StatusCode != 200 || len(response.Cookies()) != 1 {
		t.Fatal("login blocked by delivery")
	}
	newCookie := response.Cookies()[0]
	response = f.request(t, "POST", "/api/logout", nil)
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("logout blocked by delivery")
	}
	response = f.request(t, "GET", "/api/state", nil)
	_ = response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatal("logged out cookie still valid")
	}
	unblock()
	if result := <-done; result.err != nil || result.status != 200 {
		t.Fatalf("delivery failed: %+v", result)
	}
	f.cookie = newCookie
	if state := f.state(t); state.Delivery != "delivered" {
		t.Fatal("completed delivery not reflected")
	}
}

func TestDashboardUsesIndependentBoardConfiguration(t *testing.T) {
	f := newAdminFixture(t, nil)
	f.gateway.boardStop()
	file := filepath.Join(f.gateway.dir, "standalone-board.json")
	cfg := map[string]any{
		"Board":              map[string]string{"Directory": filepath.Join(f.gateway.dir, "external-board"), "Namespace": "independent"},
		"BoardServiceSocket": f.gateway.config.BoardServiceSocket,
		"Projects":           map[string]any{"acme": map[string]any{}},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	listener, cleanup, err := boardservice.Listen(f.gateway.config.BoardServiceSocket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- boardservice.New(file).Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		cleanup()
	})
	// The filesystem configuration contains only the adapter socket, never this
	// service's database location or namespace.
	if f.gateway.config.Board != nil {
		t.Fatal("test unexpectedly has bundled storage")
	}
	response := f.request(t, "POST", "/api/board", board.AdminRequest{Project: "acme", Request: board.Request{Action: "post", Body: "Independent service", RequestID: "independent-1"}})
	defer func() { _ = response.Body.Close() }()
	var result board.Response
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&result) != nil || result.Message == nil || result.Message.AuthorKind != "admin" {
		t.Fatalf("independent service unavailable: %d %+v", response.StatusCode, result)
	}
	disabled := false
	f.gateway.config.BoardEnabled = &disabled
	f.gateway.save(t)
	disabledResponse := f.request(t, "GET", "/api/board?project=acme", nil)
	defer func() { _ = disabledResponse.Body.Close() }()
	if disabledResponse.StatusCode != 503 {
		t.Fatal("dashboard bypassed disabled adapter")
	}
}
