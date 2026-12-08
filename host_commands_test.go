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
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/localhost"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
)

func localHostFixture(t *testing.T) (*gatewayFixture, localhost.Options) {
	t.Helper()
	f := newGatewayFixture(t)
	env := filepath.Join(f.dir, "storage.env")
	data := "META_URL='postgres://anton@db.example.test/anton?sslmode=verify-full'\n" +
		"META_PASSWORD='test-only-password'\nR2_ENDPOINT='https://account.r2.cloudflarestorage.com'\n" +
		"R2_BUCKET=anton\nACCESS_KEY=test-access\nSECRET_KEY=test-secret\nJUICEFS_VOLUME=anton-fs\n" +
		"JUICEFS_MOUNTPOINT='" + f.dir + "'\n"
	if err := os.WriteFile(env, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return f, localhost.Options{Dir: filepath.Join(f.dir, "private $state"), Env: env, Gateway: f.configFile, HostKey: f.config.HostKeyFile, Image: "anton-fs-test", Port: 2223}
}

func TestLocalHostInitPreservesPolicyAndSecrets(t *testing.T) {
	f, o := localHostFixture(t)
	p0 := f.config.Projects["acme"]
	p0.StateRoot = filepath.Join(f.dir, "agent-state")
	f.config.Projects["acme"] = p0
	f.save(t)
	before, err := os.ReadFile(o.Gateway)
	if err != nil {
		t.Fatal(err)
	}
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "storage.secret", "gateway.secret", "host_key.secret", "host_key.pub", "host.json", "compose.json"} {
		info, err := os.Stat(filepath.Join(o.Dir, name))
		want := os.FileMode(0600)
		if name == "" {
			want = 0700
		}
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("deployment file %q does not have private permissions: %v", name, err)
		}
	}
	cfg, err := gateway.ReadConfig(filepath.Join(o.Dir, "gateway.secret"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Users, f.config.Users) || !reflect.DeepEqual(cfg.Projects["acme"].Roles, f.config.Projects["acme"].Roles) {
		t.Fatal("initialization changed user identities, memberships, or directory grants")
	}
	host, err := localhost.Load(o.Dir)
	if err != nil || cfg.Board == nil || host.BoardNamespace == "" || cfg.Board.Namespace != host.BoardNamespace {
		t.Fatal("board namespace was not persisted with deployment")
	}
	compose, err := os.ReadFile(filepath.Join(o.Dir, "compose.json"))
	if err != nil || !bytes.Contains(compose, []byte("swarm-board-"+host.BoardNamespace)) || !bytes.Contains(compose, []byte("/var/lib/swarm-boards")) {
		t.Fatal("board history has no stable local volume")
	}
	p := cfg.Projects["acme"]
	if p.Root != "/srv/juicefs/data" || p.RunsRoot != "/srv/juicefs/runs" || p.RuntimeRoot != "/srv/agent-runtime" || p.StateRoot != "/srv/juicefs/agent-state" {
		t.Fatal("project subdirectories were not preserved inside the worker mount")
	}
	after, err := os.ReadFile(o.Gateway)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("source gateway configuration was modified")
	}
	key, err := mountclient.HostKeyText(filepath.Join(o.Dir, "host_key.pub"))
	expected, readErr := os.ReadFile(filepath.Join(o.Dir, "host_key.secret"))
	original, originalErr := os.ReadFile(o.HostKey)
	if err != nil || readErr != nil || originalErr != nil || !bytes.Equal(original, expected) || !strings.HasPrefix(key, "ssh-ed25519 ") {
		t.Fatal("existing gateway identity was not preserved")
	}
	if err := localhost.Init(t.Context(), o); err == nil {
		t.Fatal("initialization overwrote an existing deployment")
	}
	address, err := localhost.Address(o.Dir)
	if err != nil || address != "127.0.0.1:2223" {
		t.Fatalf("wrong local address: %s, %v", address, err)
	}
}

func TestLocalHostInitRejectsInvalidInputs(t *testing.T) {
	for _, test := range []string{"volume root", "outside mount", "unclean root", "no users", "client roles", "password URL", "query password", "encoded query password", "R2 credentials", "wrong storage", "inherited password", "source and image", "invalid port", "encrypted key"} {
		t.Run(test, func(t *testing.T) {
			f, o := localHostFixture(t)
			p := f.config.Projects["acme"]
			env, err := os.ReadFile(o.Env)
			if err != nil {
				t.Fatal(err)
			}
			switch test {
			case "volume root":
				p.Root = f.dir
			case "outside mount":
				p.RunsRoot = "/other/runs"
			case "unclean root":
				p.Root += "/../data"
			case "no users":
				f.config.Users = nil
			case "client roles":
				p.Agents = map[string][]string{"untrusted": {"backend"}}
			case "password URL":
				env = bytes.ReplaceAll(env, []byte("anton@db"), []byte("anton:password@db"))
			case "query password":
				env = bytes.ReplaceAll(env, []byte("sslmode=verify-full"), []byte("sslmode=require&password=private-invalid-value"))
			case "encoded query password":
				env = bytes.ReplaceAll(env, []byte("sslmode=verify-full"), []byte("%70assword=private-invalid-value"))
			case "R2 credentials":
				env = bytes.ReplaceAll(env, []byte("https://account"), []byte("https://fake:private-invalid-value@account"))
			case "wrong storage":
				env = bytes.ReplaceAll(env, []byte("account.r2.cloudflarestorage.com"), []byte("other.example.test"))
			case "inherited password":
				t.Setenv("META_PASSWORD", "inherited-password-must-not-be-used")
				env = bytes.ReplaceAll(env, []byte("META_PASSWORD='test-only-password'\n"), nil)
			case "source and image":
				o.Source = f.dir
			case "invalid port":
				o.Port = 0
			case "encrypted key":
				if err := os.WriteFile(o.HostKey, []byte("not an SSH private key"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			f.config.Projects["acme"] = p
			f.save(t)
			if err := os.WriteFile(o.Env, env, 0600); err != nil {
				t.Fatal(err)
			}
			if err := localhost.Init(t.Context(), o); err == nil {
				t.Fatal("invalid local hosting input was accepted")
			} else if strings.Contains(err.Error(), "private-invalid-value") {
				t.Fatal("rejected credential leaked in error")
			}
			if _, err := os.Stat(o.Dir); !os.IsNotExist(err) {
				t.Fatal("invalid initialization created deployment state")
			}
		})
	}
}

func TestLocalHostEnvironmentQuotingAndErrors(t *testing.T) {
	_, o := localHostFixture(t)
	password := "quote' dollar$ backtick` and newline\n"
	f, err := os.OpenFile(o.Env, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(f, "META_PASSWORD='%s'\n", strings.ReplaceAll(password, "'", "'\"'\"'")); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `source "$1"; printf '%s' "$META_PASSWORD"`, "check", filepath.Join(o.Dir, "storage.secret"))
	output, err := cmd.Output()
	if err != nil || string(output) != password {
		t.Fatal("packaged password changed during shell quoting")
	}
	_, bad := localHostFixture(t)
	if err := os.WriteFile(bad.Env, []byte("echo NEVER-PRINT-THIS >&2\nexit 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := localhost.Init(t.Context(), bad); err == nil || strings.Contains(err.Error(), "NEVER-PRINT-THIS") {
		t.Fatal("source failure did not redact subprocess output")
	}
}

func TestLocalHostComposeAndGeneratedIdentity(t *testing.T) {
	_, o := localHostFixture(t)
	o.HostKey = ""
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(o.Dir, "compose.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Services map[string]struct {
			Privileged bool
			Cgroup     string
			Build      any
			Ports      []struct {
				HostIP string `json:"host_ip"`
				Target int
			}
			Secrets []string
		}
		Secrets map[string]struct{ File string }
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	s := cfg.Services["gateway"]
	if !s.Privileged || s.Cgroup != "host" || s.Build != nil || len(s.Ports) != 1 || s.Ports[0].HostIP != "127.0.0.1" || s.Ports[0].Target != 2222 || len(s.Secrets) != 3 {
		t.Fatal("Compose did not retain local-only networking, isolation prerequisites, and secret mounts")
	}
	if !strings.Contains(cfg.Secrets["storage_config"].File, "$$state") || strings.Contains(string(data), "test-only-password") {
		t.Fatal("Compose interpolates a literal path or exposes credentials")
	}
	if _, err := mountclient.HostKeyText(filepath.Join(o.Dir, "host_key.pub")); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("ANTONFS_TEST_COMPOSE") == "1" {
		cmd := exec.CommandContext(t.Context(), "docker", "compose", "--env-file", "/dev/null", "--file", filepath.Join(o.Dir, "compose.json"), "config", "--format", "json")
		output, err := cmd.Output()
		if err != nil {
			t.Fatal("Docker Compose rejected the generated deployment:", err)
		}
		var normalized struct {
			Secrets map[string]struct{ File string }
		}
		// Compose re-escapes dollars when rendering a reusable configuration.
		if err := json.Unmarshal(output, &normalized); err != nil || strings.ReplaceAll(normalized.Secrets["storage_config"].File, "$$", "$") != filepath.Join(o.Dir, "storage.secret") {
			t.Fatalf("Docker Compose changed a literal path: got %q, want %q (parse error: %v)", normalized.Secrets["storage_config"].File, filepath.Join(o.Dir, "storage.secret"), err)
		}
	}
	_, sourceOptions := localHostFixture(t)
	sourceOptions.HostKey = ""
	sourceOptions.Image = ""
	sourceOptions.Source = t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceOptions.Source, "deploy"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.mod", "deploy/Dockerfile.worker"} {
		if err := os.WriteFile(filepath.Join(sourceOptions.Source, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := localhost.Init(t.Context(), sourceOptions); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join(sourceOptions.Dir, "compose.json"))
	if err != nil || !bytes.Contains(data, []byte(`"target": "hosted"`)) {
		t.Fatal("source deployment did not build the hosted worker")
	}
}

func TestLocalHostLifecycleCommands(t *testing.T) {
	_, o := localHostFixture(t)
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	record := filepath.Join(bin, "arguments")
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ANTONFS_TEST_DOCKER_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ANTONFS_TEST_DOCKER_ARGS", record)
	for _, test := range []struct {
		action        string
		build, follow bool
		want          string
	}{
		{"up", true, false, "up\n--detach\n--wait\n--wait-timeout\n180\n--build\n"},
		{"up", false, false, "up\n--detach\n--wait\n--wait-timeout\n180\n"},
		{"down", false, false, "down\n--timeout\n30\n"},
		{"status", false, false, "ps\n--all\n"},
		{"logs", false, true, "logs\n--tail\n50\n--follow\ngateway\n"},
	} {
		t.Run(test.action+test.want, func(t *testing.T) {
			if err := localhost.Run(t.Context(), o.Dir, test.action, test.build, test.follow, io.Discard, io.Discard); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(record)
			if err != nil || !strings.HasSuffix(string(data), test.want) || !strings.Contains(string(data), "--env-file\n/dev/null\n") || !strings.Contains(string(data), "--project-name\nanton-fs-local\n") || strings.Contains(string(data), "test-only-password") || strings.Contains(string(data), "--volumes") {
				t.Fatalf("unsafe lifecycle invocation: %q, %v", data, err)
			}
		})
	}
	if err := os.Chmod(filepath.Join(o.Dir, "storage.secret"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := localhost.Run(t.Context(), o.Dir, "up", true, false, io.Discard, io.Discard); err == nil {
		t.Fatal("up accepted exposed credential file")
	}
}

func TestLocalLoginPinsConfiguredHost(t *testing.T) {
	f, o := localHostFixture(t)
	f.start(t)
	_, port, err := net.SplitHostPort(f.address)
	if err != nil {
		t.Fatal(err)
	}
	o.Port, err = strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(o.Dir, "client.json")
	if err := runCommand([]string{"login", "--local", "--state-dir", o.Dir, "--user", "alice", "--identity", f.aliceKeyFile, "--profile", profile}); err != nil {
		t.Fatal(err)
	}
	p, err := mountclient.Load(profile)
	key, keyErr := mountclient.HostKeyText(filepath.Join(o.Dir, "host_key.pub"))
	if err != nil || keyErr != nil || p.Server != f.address || p.User != "alice" || p.HostKey != key {
		t.Fatal("local login failed to preserve the administrator's pinned host identity")
	}
	if err := runCommand([]string{"login", "--local", "--state-dir", o.Dir, "--server", f.address}); err == nil {
		t.Fatal("local login accepted an overridden server")
	}
}

func TestLocalHostCommandHelpAndValidation(t *testing.T) {
	for _, args := range [][]string{{"host", "init", "--help"}, {"host", "up", "--help"}, {"doctor", "--help"}} {
		if err := runCommand(args); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("help failed: %v", err)
		}
	}
	for _, args := range [][]string{{"host", "delete"}, {"host", "up", "unexpected"}, {"host", "logs", "--build"}, {"doctor", "--backend", "fskit"}, {"doctor", "unexpected"}} {
		if err := runCommand(args); err == nil {
			t.Fatalf("accepted invalid command %v", args)
		}
	}
	if _, err := localhost.Load(t.TempDir()); err == nil {
		t.Fatal("uninitialized host accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := localhost.Doctor(ctx, io.Discard); err == nil {
		t.Fatal("doctor ignored cancellation")
	}
}

func TestLocalHostPolicyDeliveryUsesStdin(t *testing.T) {
	_, o := localHostFixture(t)
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	argsFile, inputFile := filepath.Join(bin, "args"), filepath.Join(bin, "stdin")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$ANTONFS_TEST_PUBLISH_ARGS"
case " $* " in
  *" ps "*)
    if [ "$ANTONFS_TEST_PUBLISH_OFFLINE" != 1 ]; then printf 'test-container\n'; fi
    ;;
  *" exec "*)
    cat > "$ANTONFS_TEST_PUBLISH_STDIN"
    exit "${ANTONFS_TEST_PUBLISH_FAIL:-0}"
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ANTONFS_TEST_PUBLISH_ARGS", argsFile)
	t.Setenv("ANTONFS_TEST_PUBLISH_STDIN", inputFile)
	payload := []byte("policy-content-must-not-appear-in-process-arguments")
	if applied, err := localhost.PublishPolicy(t.Context(), o.Dir, payload); err != nil || !applied {
		t.Fatalf("delivery failed: %v", err)
	}
	args, _ := os.ReadFile(argsFile)
	input, _ := os.ReadFile(inputFile)
	if bytes.Contains(args, payload) || !bytes.Equal(input, payload) || !bytes.Contains(args, []byte("exec\n-T\ngateway\n")) {
		t.Fatal("policy delivery did not use the trusted worker and stdin")
	}
	t.Setenv("ANTONFS_TEST_PUBLISH_OFFLINE", "1")
	if applied, err := localhost.PublishPolicy(t.Context(), o.Dir, payload); err != nil || applied {
		t.Fatal("stopped worker was reported as updated")
	}
	t.Setenv("ANTONFS_TEST_PUBLISH_OFFLINE", "0")
	t.Setenv("ANTONFS_TEST_PUBLISH_FAIL", "1")
	if applied, err := localhost.PublishPolicy(t.Context(), o.Dir, payload); err == nil || applied {
		t.Fatal("failed worker update was reported as applied")
	}
}

func TestLocalHostUpUpgradesLegacyPolicyMount(t *testing.T) {
	_, o := localHostFixture(t)
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	host, err := localhost.Load(o.Dir)
	if err != nil {
		t.Fatal(err)
	}
	host.PersistentCache = false
	hostData, err := json.Marshal(host)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.Dir, "host.json"), hostData, 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(o.Dir, "compose.json")
	data, _ := os.ReadFile(file)
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	service := doc["services"].(map[string]any)["gateway"].(map[string]any)
	volumes := service["volumes"].([]any)
	service["volumes"] = volumes[:1]
	delete(service, "environment")
	service["mem_limit"] = "2g"
	data, _ = json.Marshal(doc)
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := localhost.Run(t.Context(), o.Dir, "up", true, false, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(file)
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	service = doc["services"].(map[string]any)["gateway"].(map[string]any)
	volumes = service["volumes"].([]any)
	policyMount := volumes[1].(map[string]any)
	if len(volumes) != 3 || policyMount["target"] != "/run/anton-fs-policy" || policyMount["read_only"] != true || policyMount["source"] != strings.ReplaceAll(o.Dir, "$", "$$") || service["mem_limit"] != "2g" {
		t.Fatal("policy mount upgrade lost settings or incorrectly expanded a literal path")
	}
}

func TestLocalBoardUsesLivePolicyAndPrivateStdin(t *testing.T) {
	_, o := localHostFixture(t)
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	record, input := filepath.Join(bin, "args"), filepath.Join(bin, "input")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$SWARM_TEST_ARGS"
cat > "$SWARM_TEST_INPUT"
printf '{"NextCursor":0,"Replayed":false}\n'
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SWARM_TEST_ARGS", record)
	t.Setenv("SWARM_TEST_INPUT", input)
	request := board.AdminRequest{Project: "new-project", Request: board.Request{Action: "post", Body: "private board body", RequestID: "new-1"}}
	if _, err := localhost.Board(t.Context(), o.Dir, request); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(args), "board-worker\n--config\n/run/anton-fs-policy/gateway.secret\n") || bytes.Contains(args, []byte(request.Request.Body)) {
		t.Fatal("board worker used stale policy or exposed post in arguments")
	}
	data, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	var got board.AdminRequest
	if json.Unmarshal(data, &got) != nil || got != request {
		t.Fatal("board input changed")
	}
}

func TestLocalHostPersistentCacheUpgrade(t *testing.T) {
	_, o := localHostFixture(t)
	t.Setenv("JUICEFS_CACHE_SIZE_MB", "999") // Only the explicit storage file is authoritative.
	if err := localhost.Init(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	host, err := localhost.Load(o.Dir)
	if err != nil {
		t.Fatal(err)
	}
	storage, err := os.ReadFile(filepath.Join(o.Dir, "storage.secret"))
	if err != nil {
		t.Fatal(err)
	}
	if !host.PersistentCache || !bytes.Contains(storage, []byte("JUICEFS_CACHE_SIZE_MB='1024'")) {
		t.Fatal("new deployment lacks explicit cache defaults")
	}
	file := filepath.Join(o.Dir, "compose.json")
	read := func() map[string]any {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	write := func(path string, v any) {
		t.Helper()
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	count := func(doc map[string]any) int {
		n := 0
		for _, value := range doc["services"].(map[string]any)["gateway"].(map[string]any)["volumes"].([]any) {
			if value.(map[string]any)["target"] == "/var/cache/anton-fs" {
				n++
			}
		}
		return n
	}
	doc := read()
	if count(doc) != 1 || doc["volumes"].(map[string]any)["read_cache"].(map[string]any)["name"] != "swarm-cache-"+host.BoardNamespace {
		t.Fatal("cache volume has no stable private namespace")
	}
	// Model an older generated deployment with no persistent cache.
	host.PersistentCache = false
	write(filepath.Join(o.Dir, "host.json"), host)
	service := doc["services"].(map[string]any)["gateway"].(map[string]any)
	var volumes []any
	for _, value := range service["volumes"].([]any) {
		if value.(map[string]any)["target"] != "/var/cache/anton-fs" {
			volumes = append(volumes, value)
		}
	}
	service["volumes"] = volumes
	service["mem_limit"] = "2g"
	delete(doc["volumes"].(map[string]any), "read_cache")
	write(file, doc)
	fake := t.TempDir()
	record := filepath.Join(fake, "called")
	if err := os.WriteFile(filepath.Join(fake, "docker"), []byte("#!/bin/sh\nprintf called > \"$SWARM_CACHE_CALLED\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SWARM_CACHE_CALLED", record)
	up := func() {
		t.Helper()
		if err := localhost.Run(t.Context(), o.Dir, "up", false, false, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	up()
	if count(read()) != 0 {
		t.Fatal("legacy cache settings changed without opt-in")
	}
	if err := localhost.EnableCache(t.Context(), o.Dir); err != nil {
		t.Fatal(err)
	}
	up()
	first, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	up()
	second, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) || count(read()) != 1 || read()["services"].(map[string]any)["gateway"].(map[string]any)["mem_limit"] != "2g" {
		t.Fatal("cache setup is not stable or lost unrelated settings")
	}
	after, err := os.ReadFile(filepath.Join(o.Dir, "storage.secret"))
	if err != nil || !bytes.Equal(storage, after) {
		t.Fatal("cache upgrade changed private storage settings")
	}
	doc = read()
	service = doc["services"].(map[string]any)["gateway"].(map[string]any)
	for _, value := range service["volumes"].([]any) {
		m := value.(map[string]any)
		if m["target"] == "/var/cache/anton-fs" {
			m["source"] = "custom-existing-volume"
		}
	}
	write(file, doc)
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := localhost.Run(t.Context(), o.Dir, "up", false, false, io.Discard, io.Discard); err == nil {
		t.Fatal("custom cache was replaced")
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("Docker ran despite a cache storage conflict")
	}
}

func TestLocalHostCacheBudgetValidation(t *testing.T) {
	for _, setting := range []string{"JUICEFS_BUFFER_SIZE_MB=0", "JUICEFS_PREFETCH=65", "JUICEFS_CACHE_SIZE_MB=-1", "JUICEFS_MAX_READAHEAD_MB=100", "JUICEFS_CACHE_FREE_SPACE_RATIO=1", "JUICEFS_CACHE_SIZE_MB=private-invalid-value"} {
		t.Run(strings.Split(setting, "=")[0], func(t *testing.T) {
			_, o := localHostFixture(t)
			data, err := os.ReadFile(o.Env)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(o.Env, append(data, []byte(setting+"\n")...), 0600); err != nil {
				t.Fatal(err)
			}
			if err := localhost.Init(t.Context(), o); err == nil || strings.Contains(err.Error(), "private-invalid-value") {
				t.Fatal("invalid or private cache budget accepted/leaked")
			}
			if _, err := os.Stat(o.Dir); !os.IsNotExist(err) {
				t.Fatal("invalid cache budget created deployment state")
			}
		})
	}
}

func TestFailedCacheOptInPreservesStartup(t *testing.T) {
	for _, change := range []string{"directory", "budget", "mount", "namespace"} {
		t.Run(change, func(t *testing.T) {
			_, o := localHostFixture(t)
			if err := localhost.Init(t.Context(), o); err != nil {
				t.Fatal(err)
			}
			host, err := localhost.Load(o.Dir)
			if err != nil {
				t.Fatal(err)
			}
			host.PersistentCache = false
			data, err := json.Marshal(host)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(o.Dir, "host.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			composeFile := filepath.Join(o.Dir, "compose.json")
			if change == "directory" || change == "budget" {
				file, err := os.OpenFile(filepath.Join(o.Dir, "storage.secret"), os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				setting := "JUICEFS_CACHE_DIR=/custom/cache\n"
				if change == "budget" {
					setting = "JUICEFS_BUFFER_SIZE_MB=0\n"
				}
				_, writeErr := io.WriteString(file, setting)
				if err := errors.Join(writeErr, file.Close()); err != nil {
					t.Fatal(err)
				}
			} else {
				data, err := os.ReadFile(composeFile)
				if err != nil {
					t.Fatal(err)
				}
				var doc map[string]any
				if err := json.Unmarshal(data, &doc); err != nil {
					t.Fatal(err)
				}
				if change == "namespace" {
					doc["volumes"].(map[string]any)["read_cache"] = map[string]any{"name": "custom-existing-cache"}
				} else {
					for _, v := range doc["services"].(map[string]any)["gateway"].(map[string]any)["volumes"].([]any) {
						m := v.(map[string]any)
						if m["target"] == "/var/cache/anton-fs" {
							m["source"] = "custom-existing-cache"
						}
					}
				}
				data, err = json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(composeFile, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(composeFile)
			if err != nil {
				t.Fatal(err)
			}
			if err := localhost.EnableCache(t.Context(), o.Dir); err == nil {
				t.Fatal("unsafe cache opt-in succeeded")
			}
			host, err = localhost.Load(o.Dir)
			if err != nil || host.PersistentCache {
				t.Fatal("failed opt-in persisted cache flag")
			}
			after, err := os.ReadFile(composeFile)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("failed opt-in changed Compose storage")
			}
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			if err := localhost.Run(t.Context(), o.Dir, "up", false, false, io.Discard, io.Discard); err != nil {
				t.Fatalf("failed opt-in wedged startup: %v", err)
			}
		})
	}
}

func TestLocalHostDemoPreset(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "demo")
	opts := localhost.Options{Demo: true, DryRun: true, Dir: dir, Image: "swarm-fs-demo:test", Port: 2224}
	if err := localhost.Init(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("demo dry run created state: %v", err)
	}
	opts.DryRun = false
	if err := localhost.Init(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	host, err := localhost.Load(dir)
	if err != nil || !host.Demo || host.BoardNamespace == "" {
		t.Fatalf("missing demo identity: %+v %v", host, err)
	}
	cfg, err := gateway.ReadConfig(filepath.Join(dir, "gateway.secret"))
	if err != nil {
		t.Fatal(err)
	}
	writer, err := mountclient.Load(filepath.Join(dir, "writer.json"))
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := mountclient.Load(filepath.Join(dir, "reviewer.json"))
	if err != nil {
		t.Fatal(err)
	}
	if writer.User != "writer" || reviewer.User != "reviewer" || writer.Server != "127.0.0.1:2224" ||
		reviewer.Server != writer.Server || reviewer.HostKey != writer.HostKey || reviewer.IdentityFile == writer.IdentityFile ||
		cfg.Users["writer"].PublicKeys[0] == cfg.Users["reviewer"].PublicKeys[0] {
		t.Fatal("demo profiles must use separate identities pinned to the same gateway")
	}
	for _, key := range []string{writer.IdentityFile, reviewer.IdentityFile} {
		info, err := os.Stat(key)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("demo client key is missing or not private: %v", err)
		}
	}
	grants := cfg.Projects["lab"].Roles
	if cfg.Execution == nil || len(grants["writer"]) != 3 || !grants["writer"][2].Writable ||
		len(grants["reviewer"]) != 1 || grants["reviewer"][0].Writable || grants["reviewer"][0].Target != "/project/experiments" {
		t.Fatalf("incorrect demo execution policy or role grants: %+v", grants)
	}
	compose, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err != nil || !bytes.Contains(compose, []byte("swarm-fs-demo-"+host.BoardNamespace)) ||
		!bytes.Contains(compose, []byte("/var/lib/swarm-demo")) || bytes.Contains(compose, []byte("swarm-board-")) {
		t.Fatalf("demo lacks separate storage or starts the optional board: %v", err)
	}
	if err := localhost.Init(t.Context(), opts); err == nil {
		t.Fatal("demo initialization replaced existing state")
	}
}
