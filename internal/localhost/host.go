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

// Package localhost provisions private Docker Compose deployments.
package localhost

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/MikeLuu99/swarm-fs/internal/boardconfig"
	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
	"github.com/MikeLuu99/swarm-fs/scripts"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// Options are selected by the trusted local administrator, never a mount client.
type Options struct {
	Dir, Env, Gateway, HostKey string
	Source, Image              string
	Port                       int
	DryRun                     bool
	NoBoard                    bool
	Demo                       bool
	Team                       *TeamOptions
	boardNamespace             string
}

type Config struct {
	Port            int
	BoardNamespace  string
	PersistentCache bool   `json:",omitempty"`
	Demo            bool   `json:",omitempty"`
	Team            string `json:",omitempty"`
}

const composeProject = "anton-fs-local"

func (c Config) projectName() string {
	if c.Demo {
		return "swarm-fs-demo-" + c.BoardNamespace
	}
	if c.Team != "" {
		return "swarm-fs-team-" + c.BoardNamespace
	}
	return composeProject
}

func DefaultDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "anton-fs", "local"), nil
}

// Init prepares a new private deployment, writing it only outside a dry run.
// Existing deployments and cloud storage are never replaced.
func Init(ctx context.Context, o Options) error {
	if o.Port < 1 || o.Port > 65535 || (!o.Demo && (o.Env == "" || (o.Gateway == "" && o.Team == nil))) {
		return fmt.Errorf("host init requires --env, --gateway, and a port in 1..65535")
	}
	if o.Demo && (o.Team != nil || o.Env != "" || o.Gateway != "" || o.HostKey != "") {
		return fmt.Errorf("demo requires a fresh configuration and SSH identities")
	}
	if o.Team != nil && o.Gateway != "" {
		return fmt.Errorf("team policy is generated from approved public keys")
	}
	if o.Source != "" && o.Image != "" {
		return fmt.Errorf("choose --source for a local build or --image for an existing worker image")
	}
	if o.Image == "" {
		var err error
		o.Source, err = findSource(o.Source)
		if err != nil {
			return err
		}
		o.Image = "anton-fs-local"
		if o.Demo {
			o.Image = "swarm-fs-demo"
		}
		if o.Team != nil {
			o.Image = "swarm-fs-team"
		}
	}
	if strings.HasPrefix(o.Image, "-") || strings.ContainsAny(o.Image, " \t\n\r\x00") {
		return fmt.Errorf("invalid worker image name")
	}
	dir, err := filepath.Abs(o.Dir)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return fmt.Errorf("state directory must be new; refusing to replace an existing deployment")
	}
	namespace := make([]byte, 16)
	if _, err := rand.Read(namespace); err != nil {
		return err
	}
	o.boardNamespace = fmt.Sprintf("%x", namespace)
	host := Config{Port: o.Port, BoardNamespace: o.boardNamespace, PersistentCache: true, Demo: o.Demo}
	cfg := gateway.Config{MaxSessionSeconds: 3600, MaxConnections: 64}
	var storage, sourceMount string
	files := map[string][]byte{}
	if o.Demo {
		storage, sourceMount = "JUICEFS_CACHE_DIR=/var/cache/anton-fs\n", "/srv/juicefs"
		if err := configureDemo(&cfg, files); err != nil {
			return err
		}
	} else {
		settings, err := loadEnvironment(ctx, o.Env)
		if err != nil {
			return err
		}
		storage, sourceMount, err = storageConfig(ctx, settings)
		if err != nil {
			return err
		}
		if o.Team != nil {
			host.Team = o.Team.Project
			if err := configureTeam(&cfg, *o.Team, sourceMount, o.boardNamespace); err != nil {
				return err
			}
		} else {
			gatewayData, err := os.ReadFile(o.Gateway)
			if err != nil {
				return err
			}
			if err := cfg.Decode(gatewayData); err != nil {
				return fmt.Errorf("invalid gateway configuration: %w", err)
			}
		}
	}
	if cfg.Board != nil {
		return fmt.Errorf("existing board storage is not imported automatically; use its existing state directory to preserve history")
	}
	if err := normalizeGateway(&cfg, sourceMount); err != nil {
		return err
	}
	o.NoBoard = o.Demo || o.NoBoard || (cfg.BoardEnabled != nil && !*cfg.BoardEnabled)
	if o.NoBoard {
		cfg.BoardEnabled = new(false)
	} else {
		cfg.Board = &boardconfig.Config{Directory: "/var/lib/swarm-boards", Namespace: o.boardNamespace}
	}
	if err := validateHostedPolicy(&cfg); err != nil {
		return fmt.Errorf("invalid gateway configuration: %w", err)
	}
	key, err := hostKey(o.HostKey)
	if err != nil {
		return err
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return fmt.Errorf("host key must be a valid, unencrypted SSH private key")
	}
	if o.Demo {
		if err := writeDemoProfiles(files, dir, o.Port, ssh.MarshalAuthorizedKey(signer.PublicKey())); err != nil {
			return err
		}
	}
	gatewayJSON, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	composeJSON, err := composeConfig(dir, o, host)
	if err != nil {
		return err
	}
	localJSON, err := json.Marshal(host)
	if err != nil {
		return err
	}
	if o.DryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("create new private state directory: %w", err)
	}
	for name, data := range map[string][]byte{
		"storage.secret":  []byte(storage),
		"gateway.secret":  append(gatewayJSON, '\n'),
		"host_key.secret": key,
		"host_key.pub":    ssh.MarshalAuthorizedKey(signer.PublicKey()),
		"compose.json":    composeJSON,
		"host.json":       append(localJSON, '\n'),
	} {
		files[name] = data
	}
	for name, data := range files {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return fmt.Errorf("write private deployment file: %w", err)
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func Load(dir string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(filepath.Join(dir, "host.json"))
	if err != nil {
		return cfg, fmt.Errorf("local host is not configured; run swarm-fs host init first")
	}
	if json.Unmarshal(data, &cfg) != nil || cfg.Port < 1 || cfg.Port > 65535 {
		return cfg, fmt.Errorf("invalid local host configuration")
	}
	if (cfg.Demo || cfg.Team != "") && !teamNamespace(cfg.BoardNamespace) {
		return cfg, fmt.Errorf("invalid preset deployment namespace")
	}
	return cfg, nil
}

type RunOptions struct{ Build, Follow, Cache bool }

// Run verifies the selected deployment before running Docker commands. Startup
// and shutdown still use Compose to manage the existing project's resources.
func Run(ctx context.Context, dir, action string, options RunOptions, stdout, stderr io.Writer) error {
	host, err := Load(dir)
	if err != nil {
		return err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	if action == "up" || action == "down" {
		lock, err := lockLifecycle()
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
	}
	worker, err := findWorker(ctx, dir)
	if err != nil {
		return err
	}
	args := composeArgs(dir, host.projectName())
	switch action {
	case "up":
		for _, name := range []string{"storage.secret", "gateway.secret", "host_key.secret"} {
			info, err := os.Lstat(filepath.Join(dir, name))
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
				return fmt.Errorf("%s must be a private regular file (chmod 600)", name)
			}
		}
		if options.Cache {
			if err := EnableCache(ctx, dir); err != nil {
				return err
			}
		}
		if err := enablePolicyMount(dir); err != nil {
			return err
		}
		if err := enableBoardStorage(dir); err != nil {
			return err
		}
		host, err := Load(dir)
		if err != nil {
			return err
		}
		if host.PersistentCache {
			if err := enableCacheStorage(ctx, dir, host.BoardNamespace); err != nil {
				return err
			}
		}
		args = append(args, "up", "--detach", "--wait", "--wait-timeout", "180")
		if options.Build {
			args = append(args, "--build")
		}
	case "down":
		if worker.ID == "" {
			return nil
		}
		args = append(args, "down", "--timeout", "30")
	case "status":
		if worker.ID == "" {
			_, err := fmt.Fprintln(stdout, "No local worker for this state directory.")
			return err
		}
		args = []string{"ps", "--all", "--filter", "id=" + worker.ID}
	case "logs":
		if worker.ID == "" {
			return fmt.Errorf("no local worker for this state directory; run swarm-fs host up")
		}
		args = []string{"logs", "--tail", "50"}
		if options.Follow {
			args = append(args, "--follow")
		}
		args = append(args, worker.ID)
	default:
		return fmt.Errorf("unknown host action %q", action)
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("local worker %s failed; check Docker/OrbStack: %w", action, err)
	}
	return nil
}

func composeArgs(dir, project string) []string {
	return []string{"compose", "--env-file", "/dev/null", "--project-name", project, "--project-directory", dir, "--file", filepath.Join(dir, "compose.json")}
}

// The CLI keeps one Compose project per Docker host. Serialize local CLI
// startup and shutdown so two state directories cannot both claim a free slot.
func lockLifecycle() (*os.File, error) {
	dir, err := DefaultDir()
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(parent, "lifecycle.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("cannot lock local worker lifecycle; another host up or down may be running: %w", err)
	}
	return f, nil
}

type worker struct{ ID, State, Directory, Config, Service string }

// ForeignDeploymentError identifies a worker owned by a different Compose deployment.
type ForeignDeploymentError struct {
	Directory string
}

func (e *ForeignDeploymentError) Error() string {
	return fmt.Sprintf("local Docker worker belongs to a different deployment (%q); use its original state directory or stop it using its original setup", e.Directory)
}

func findWorker(ctx context.Context, dir string) (worker, error) {
	host, err := Load(dir)
	if err != nil {
		return worker{}, err
	}
	project := host.projectName()
	const format = `{"ID":{{json .ID}},"State":{{json .State}},` +
		`"Directory":{{json (.Label "com.docker.compose.project.working_dir")}},` +
		`"Config":{{json (.Label "com.docker.compose.project.config_files")}},` +
		`"Service":{{json (.Label "com.docker.compose.service")}}}`
	data, err := exec.CommandContext(ctx, "docker", "ps", "--all", "--no-trunc", "--filter",
		"label=com.docker.compose.project="+project, "--format", format).Output()
	if err != nil {
		return worker{}, fmt.Errorf("cannot inspect the local worker; check Docker/OrbStack: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return worker{}, nil
	}
	var current worker
	if err := json.Unmarshal(data, &current); err != nil || len(current.ID) != 64 || strings.Trim(current.ID, "0123456789abcdef") != "" {
		return worker{}, fmt.Errorf("cannot identify a single local Docker worker for %s", project)
	}
	if current.Service != "gateway" || !samePath(current.Directory, dir) || !samePath(current.Config, filepath.Join(dir, "compose.json")) {
		return worker{}, &ForeignDeploymentError{Directory: current.Directory}
	}
	return current, nil
}

func samePath(actual, expected string) bool {
	if actual == expected {
		return true
	}
	if !filepath.IsAbs(actual) {
		return false
	}
	canonicalActual, err := filepath.EvalSymlinks(actual)
	canonicalExpected, expectedErr := filepath.EvalSymlinks(expected)
	return err == nil && expectedErr == nil && canonicalActual == canonicalExpected
}

// CONTRACT: encoding/json.MarshalIndent accepts both typed host settings and Compose documents.
func writePrivateJSON(file string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), ".swarm-config-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

// Board data gets its own durable Linux volume, never the JuiceFS mount or a
// macOS bind mount shared between SQLite writers on different kernels.
func enableBoardStorage(dir string) error {
	host, err := Load(dir)
	if err != nil {
		return err
	}
	cfg, err := gateway.ReadConfig(filepath.Join(dir, "gateway.secret"))
	if err != nil {
		return err
	}
	if host.BoardNamespace == "" {
		if cfg.Board != nil {
			host.BoardNamespace = cfg.Board.Namespace
		} else {
			id := make([]byte, 16)
			if _, err := rand.Read(id); err != nil {
				return err
			}
			host.BoardNamespace = fmt.Sprintf("%x", id)
		}
		if err := writePrivateJSON(filepath.Join(dir, "host.json"), host); err != nil {
			return err
		}
	}
	if cfg.BoardEnabled != nil && !*cfg.BoardEnabled {
		return nil
	}
	expected := boardconfig.Config{Directory: "/var/lib/swarm-boards", Namespace: host.BoardNamespace}
	if err := expected.Validate(); err != nil {
		return err
	}
	if cfg.Board != nil && *cfg.Board != expected {
		return fmt.Errorf("board storage differs from this deployment; refusing to move or replace existing history")
	}
	if cfg.Board == nil {
		cfg.Board = &expected
		if err := writePrivateJSON(filepath.Join(dir, "gateway.secret"), cfg); err != nil {
			return err
		}
	}
	file := filepath.Join(dir, "compose.json")
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	services, ok := doc["services"].(map[string]any)
	if !ok {
		return fmt.Errorf("missing local services")
	}
	service, ok := services["gateway"].(map[string]any)
	if !ok {
		return fmt.Errorf("missing local gateway service")
	}
	volumes, _ := service["volumes"].([]any)
	found := false
	for _, v := range volumes {
		m, ok := v.(map[string]any)
		if ok && m["target"] == expected.Directory {
			if m["source"] != "board_data" {
				return fmt.Errorf("custom board volume cannot be replaced automatically")
			}
			found = true
		}
	}
	definitions, _ := doc["volumes"].(map[string]any)
	if definitions == nil {
		definitions = map[string]any{}
	}
	volumeName := "swarm-board-" + host.BoardNamespace
	if definition, ok := definitions["board_data"].(map[string]any); ok && definition["name"] != volumeName {
		return fmt.Errorf("board volume namespace mismatch; no data changes performed")
	}
	if found && definitions["board_data"] != nil {
		return nil
	}
	if !found {
		service["volumes"] = append(volumes, map[string]any{"type": "volume", "source": "board_data", "target": expected.Directory})
	}
	definitions["board_data"] = map[string]any{"name": volumeName}
	doc["volumes"] = definitions
	return writePrivateJSON(file, doc)
}

// enablePolicyMount upgrades generated local deployments only when the
// operator starts the worker. Policy changes must survive container restarts.
func enablePolicyMount(dir string) error {
	file := filepath.Join(dir, "compose.json")
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("invalid local Compose configuration")
	}
	services, _ := doc["services"].(map[string]any)
	service, _ := services["gateway"].(map[string]any)
	if service == nil {
		return fmt.Errorf("local Compose gateway service is missing")
	}
	volumes, _ := service["volumes"].([]any)
	found := false
	for _, value := range volumes {
		mount, ok := value.(map[string]any)
		if ok && mount["target"] == "/run/anton-fs-policy" {
			if mount["source"] != strings.ReplaceAll(dir, "$", "$$") || mount["read_only"] != true {
				return fmt.Errorf("local policy directory must be mounted read-only from this state directory")
			}
			found = true
		}
	}
	env, ok := service["environment"].(map[string]any)
	if service["environment"] != nil && !ok {
		return fmt.Errorf("local Compose environment must use object syntax")
	}
	if found && env["ANTONFS_GATEWAY_CONFIG"] == "/run/anton-fs-policy/gateway.secret" {
		return nil
	}
	if !found {
		service["volumes"] = append(volumes, map[string]any{"type": "bind", "source": strings.ReplaceAll(dir, "$", "$$"), "target": "/run/anton-fs-policy", "read_only": true, "bind": map[string]any{"create_host_path": false}})
	}
	if env == nil {
		env = map[string]any{}
	}
	env["ANTONFS_GATEWAY_CONFIG"] = "/run/anton-fs-policy/gateway.secret"
	service["environment"] = env
	data, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".compose-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

// PublishPolicy delivers to a worker with the persistent policy directory.
// Policy contents travel on stdin, never in process arguments or output.
func PublishPolicy(ctx context.Context, dir string, data []byte) (bool, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	worker, err := findWorker(ctx, dir)
	if err != nil {
		return false, err
	}
	if worker.State != "running" {
		return false, nil
	}
	script := `set -euo pipefail
umask 077
[[ -r /run/anton-fs-policy/gateway.secret ]] || exit 1
policy=$(mktemp /run/anton-fs/gateway.XXXXXX)
trap 'rm -f "$policy"' EXIT
cat > "$policy"
cmp -s "$policy" /run/anton-fs-policy/gateway.secret || exit 1
targets=$(jq -r '[(.Projects[].Roles[]?[]? | .Target), (.Projects[] | select(.StateRoot != null and .StateRoot != "") | "/project/state")] | unique | .[]' "$policy")
while IFS= read -r target; do
    [[ -z $target ]] && continue
    case "$target" in /project|/project/*|/memory|/memory/*|/inputs|/inputs/*) ;;
        *) exit 1 ;; esac
    case "$target/" in *'/../'*|*'/./'*|*'//'*) exit 1 ;; esac
    mkdir -p -- "/srv/agent-runtime$target"
done <<< "$targets"`
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", worker.ID, "bash", "-ec", script)
	cmd.Stdin = strings.NewReader(string(data))
	if err := cmd.Run(); err != nil {
		return false, fmt.Errorf("cannot confirm persistent policy delivery; run swarm-fs host up to upgrade the local worker")
	}
	return true, nil
}

func Doctor(ctx context.Context, out io.Writer) error {
	for _, args := range [][]string{{"info", "--format", "{{.OSType}}"}, {"compose", "version", "--short"}} {
		cmd := exec.CommandContext(ctx, "docker", args...)
		output, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("docker with Compose v2+ and a running Linux engine is required; start Docker/OrbStack")
		}
		if args[0] == "info" && strings.TrimSpace(string(output)) != "linux" {
			return fmt.Errorf("local hosting requires a Linux Docker engine")
		}
	}
	if _, err := fmt.Fprintln(out, "OK: Linux Docker engine and Docker Compose."); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, "Worker startup checks FUSE, gVisor, cgroup v2, and clone3 before serving.")
	return err
}

func findSource(source string) (string, error) {
	if source == "" {
		source, _ = os.Getwd()
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return "", err
	}
	for _, file := range []string{"go.mod", "deploy/Dockerfile.worker"} {
		if info, err := os.Stat(filepath.Join(source, file)); err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("run host init from the anton-fs checkout, pass --source PATH, or supply --image IMAGE")
		}
	}
	return source, nil
}

var storageKeys = []string{"META_URL", "META_PASSWORD", "R2_ENDPOINT", "R2_BUCKET", "JUICEFS_MOUNTPOINT"}

func loadEnvironment(ctx context.Context, file string) (map[string]string, error) {
	file, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	// The storage file is trusted shell configuration, matching storage.sh.
	// Capture both streams: a broken source command must never print credentials.
	cmd := exec.CommandContext(ctx, "bash", "-c", `set -ae; source "$1" >/dev/null; unset ACCESS_KEY SECRET_KEY JUICEFS_VOLUME; env -0`, "anton-host-init", file)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		setting := name == "ACCESS_KEY" || name == "SECRET_KEY" || name == "JUICEFS_VOLUME"
		for _, key := range append(append([]string{}, storageKeys...), cacheKeys...) {
			setting = setting || name == key
		}
		if !setting {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("could not load trusted storage file; check its path and shell syntax (output hidden)")
	}
	settings := make(map[string]string)
	for _, entry := range strings.Split(string(output), "\x00") {
		if name, value, ok := strings.Cut(entry, "="); ok {
			settings[name] = value
		}
	}
	return settings, nil
}

func storageConfig(ctx context.Context, settings map[string]string) (string, string, error) {
	for _, key := range storageKeys {
		if settings[key] == "" {
			return "", "", fmt.Errorf("missing storage setting: %s", key)
		}
	}
	if err := scripts.ValidateURLs(ctx, settings["META_URL"], settings["R2_ENDPOINT"]); err != nil {
		return "", "", err
	}
	mount := settings["JUICEFS_MOUNTPOINT"]
	if !path.IsAbs(mount) || path.Clean(mount) != mount || mount == "/" {
		return "", "", fmt.Errorf("JUICEFS_MOUNTPOINT must be a clean absolute non-root path")
	}
	cache, err := cacheSettings(settings)
	if err != nil {
		return "", "", err
	}
	var storage strings.Builder
	for _, key := range storageKeys {
		if key != "JUICEFS_MOUNTPOINT" {
			fmt.Fprintf(&storage, "%s='%s'\n", key, strings.ReplaceAll(settings[key], "'", "'\"'\"'"))
		}
	}
	for _, key := range cacheKeys {
		fmt.Fprintf(&storage, "%s='%s'\n", key, cache[key])
	}
	storage.WriteString("JUICEFS_BIN=/usr/local/bin/juicefs\nJUICEFS_MOUNTPOINT=/srv/juicefs\nJUICEFS_CACHE_DIR=/var/cache/anton-fs\n")
	return storage.String(), mount, nil
}

func normalizeGateway(cfg *gateway.Config, sourceMount string) error {
	if len(cfg.Users) == 0 || len(cfg.Projects) == 0 {
		return fmt.Errorf("gateway needs approved users and projects")
	}
	for name, project := range cfg.Projects {
		for _, field := range []*string{&project.Root, &project.RunsRoot, &project.StateRoot} {
			if field == &project.StateRoot && *field == "" {
				continue
			}
			if path.Clean(*field) != *field || !strings.HasPrefix(*field, sourceMount+"/") {
				return fmt.Errorf("project %s: Root, RunsRoot and optional StateRoot must be clean subdirectories of JUICEFS_MOUNTPOINT", name)
			}
			*field = "/srv/juicefs/" + strings.TrimPrefix(*field, sourceMount+"/")
		}
		project.RuntimeRoot = "/srv/agent-runtime"
		cfg.Projects[name] = project
	}
	if cfg.Publish != nil {
		if relative, ok := strings.CutPrefix(cfg.Publish.Directory, sourceMount+"/"); ok {
			cfg.Publish.Directory = "/srv/juicefs/" + relative
		} else if cfg.Publish.Directory == sourceMount {
			return fmt.Errorf("publish storage must be a private subdirectory of the volume")
		}
	}
	if cfg.Trace != nil {
		relative, ok := strings.CutPrefix(cfg.Trace.Directory, sourceMount+"/")
		if !ok {
			return fmt.Errorf("trace storage must be a private subdirectory of JUICEFS_MOUNTPOINT")
		}
		cfg.Trace.Directory = "/srv/juicefs/" + relative
	}
	cfg.BoardServiceSocket = "" // Use the hosted worker's private default socket.
	cfg.Listen = "0.0.0.0:2222"
	cfg.HostKeyFile = "/run/anton-fs/host_key"
	cfg.WorkerExecutable = "/usr/local/bin/anton-fs"
	cfg.Runner = sandbox.RunnerConfig{Type: "gvisor", Executable: "/usr/local/bin/runsc", CgroupParent: "/sys/fs/cgroup/anton-fs-tasks"}
	return nil
}

func validateHostedPolicy(cfg *gateway.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	for name, project := range cfg.Projects {
		if project.Identity.UID == 0 || project.Identity.GID == 0 {
			return fmt.Errorf("project %s: gVisor requires a non-root task UID and GID", name)
		}
		project.Agents = make(map[string][]string)
		for user, identity := range cfg.Users {
			if roles := identity.Projects[name]; len(roles) > 0 {
				project.Agents[user] = roles
			}
		}
		if err := project.ValidateLayout(); err != nil {
			return fmt.Errorf("project %s: %w", name, err)
		}
	}
	return nil
}

func hostKey(file string) ([]byte, error) {
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read existing SSH host key: %w", err)
		}
		return data, nil
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(key, "anton local gateway")
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(block), nil
}

func composeConfig(dir string, o Options, host Config) ([]byte, error) {
	volumes := []map[string]any{
		{"type": "bind", "source": "/sys/fs/cgroup", "target": "/sys/fs/cgroup", "bind": map[string]any{"create_host_path": false}},
		// Bind the directory so atomic policy replacements remain visible.
		{"type": "bind", "source": dir, "target": "/run/anton-fs-policy", "read_only": true, "bind": map[string]any{"create_host_path": false}},
	}
	environment := map[string]string{"ANTONFS_GATEWAY_CONFIG": "/run/anton-fs-policy/gateway.secret"}
	service := map[string]any{
		"image": o.Image, "privileged": true, "cgroup": "host", "restart": "unless-stopped", "stop_grace_period": "30s",
		"ports":       []map[string]any{{"host_ip": "127.0.0.1", "published": fmt.Sprint(o.Port), "target": 2222, "protocol": "tcp"}},
		"secrets":     []string{"storage_config", "gateway_config", "ssh_host_key"},
		"entrypoint":  []string{"bash", "-ec", "install -m 600 /run/secrets/storage_config /run/anton-fs/storage.env\ninstall -m 600 /run/secrets/gateway_config /run/anton-fs/gateway.json\ninstall -m 600 /run/secrets/ssh_host_key /run/anton-fs/host_key\nexec bash /opt/anton-fs/entrypoint.sh serve"},
		"command":     []string{},
		"healthcheck": map[string]any{"test": []string{"CMD", "bash", "-ec", "exec 3<>/dev/tcp/127.0.0.1/2222"}, "interval": "15s", "timeout": "5s", "retries": 3, "start_period": "150s"},
	}
	definitions := map[string]map[string]string{"read_cache": {"name": "swarm-cache-" + o.boardNamespace}}
	if !o.NoBoard {
		volumes = append(volumes, map[string]any{"type": "volume", "source": "board_data", "target": "/var/lib/swarm-boards"})
		definitions["board_data"] = map[string]string{"name": "swarm-board-" + o.boardNamespace}
	}
	volumes = append(volumes, map[string]any{"type": "volume", "source": "read_cache", "target": "/var/cache/anton-fs"})
	if o.Source != "" {
		build := map[string]any{"context": o.Source, "dockerfile": "deploy/Dockerfile.worker", "target": "hosted"}
		if o.Demo {
			build["args"] = map[string]string{"RUNTIME_REQUIREMENTS": "examples/ml-cpu/requirements.lock"}
		}
		service["build"] = build
	}
	if o.Demo {
		environment["ANTONFS_DEMO_ID"] = o.boardNamespace
		volumes = append(volumes, map[string]any{"type": "volume", "source": "demo_data", "target": "/var/lib/swarm-demo"})
		definitions["demo_data"] = map[string]string{"name": host.projectName()}
	}
	if o.Team != nil {
		environment["ANTONFS_TEAM_ID"] = o.boardNamespace
	}
	service["environment"] = environment
	service["volumes"] = volumes
	secrets := map[string]map[string]string{}
	for name, file := range map[string]string{"storage_config": "storage.secret", "gateway_config": "gateway.secret", "ssh_host_key": "host_key.secret"} {
		secrets[name] = map[string]string{"file": filepath.Join(dir, file)}
	}
	data, err := json.MarshalIndent(map[string]any{"name": host.projectName(), "services": map[string]any{"gateway": service}, "secrets": secrets, "volumes": definitions}, "", "  ")
	// Compose interpolates dollars even in JSON. Paths and image names are
	// administrator-supplied literals, not references to environment variables.
	return []byte(strings.ReplaceAll(string(data), "$", "$$")), err
}

func Address(dir string) (string, error) {
	cfg, err := Load(dir)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort("127.0.0.1", fmt.Sprint(cfg.Port)), nil
}

func Board(ctx context.Context, dir string, input boardrpc.AdminRequest) (protocol.BoardResponse, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return protocol.BoardResponse{}, err
	}
	worker, err := findWorker(ctx, dir)
	if err != nil {
		return protocol.BoardResponse{}, err
	}
	if worker.State != "running" {
		return protocol.BoardResponse{}, fmt.Errorf("message board unavailable; start the local worker with swarm-fs host up")
	}
	data, err := json.Marshal(input)
	if err != nil {
		return protocol.BoardResponse{}, err
	}
	args := []string{"exec", "-i", worker.ID, "/usr/local/bin/anton-fs", "board-worker", "--config", "/run/anton-fs-policy/gateway.secret"}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(string(data))
	output, err := cmd.Output()
	if err != nil {
		return protocol.BoardResponse{}, fmt.Errorf("message board unavailable; start or upgrade the local worker with swarm-fs host up")
	}
	var response protocol.BoardResponse
	if err := json.Unmarshal(output, &response); err != nil {
		return response, fmt.Errorf("invalid board response")
	}
	if response.Error != "" {
		return response, fmt.Errorf("%s", response.Error)
	}
	return response, nil
}

var cacheKeys = []string{"JUICEFS_CACHE_SIZE_MB", "JUICEFS_CACHE_FREE_SPACE_RATIO", "JUICEFS_BUFFER_SIZE_MB", "JUICEFS_MAX_READAHEAD_MB", "JUICEFS_PREFETCH"}

// CacheSettingError identifies a rejected setting without retaining its value.
type CacheSettingError struct {
	Setting string
	reason  string
}

func (e *CacheSettingError) Error() string { return e.Setting + " " + e.reason }

func cacheSettings(settings map[string]string) (map[string]string, error) {
	defaults := []string{"1024", "0.2", "64", "8", "1"}
	result := make(map[string]string)
	integer := regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)
	ratio := regexp.MustCompile(`^0\.[0-9]{1,6}$`)
	for i, key := range cacheKeys {
		value := settings[key]
		if value == "" {
			value = defaults[i]
		}
		if i == 1 {
			n, err := strconv.ParseFloat(value, 64)
			if !ratio.MatchString(value) || err != nil || n <= 0 || n >= 1 {
				return nil, &CacheSettingError{Setting: key, reason: "must be between 0 and 1, with up to six decimal places"}
			}
		} else if !integer.MatchString(value) {
			return nil, &CacheSettingError{Setting: key, reason: "must be a nonnegative decimal integer with at most 9 digits"}
		}
		result[key] = value
	}
	buffer, _ := strconv.ParseInt(result["JUICEFS_BUFFER_SIZE_MB"], 10, 64)
	readahead, _ := strconv.ParseInt(result["JUICEFS_MAX_READAHEAD_MB"], 10, 64)
	prefetch, _ := strconv.ParseInt(result["JUICEFS_PREFETCH"], 10, 64)
	switch {
	case buffer == 0:
		return nil, &CacheSettingError{Setting: "JUICEFS_BUFFER_SIZE_MB", reason: "must be positive"}
	case readahead > buffer:
		return nil, &CacheSettingError{Setting: "JUICEFS_MAX_READAHEAD_MB", reason: "must not exceed JUICEFS_BUFFER_SIZE_MB"}
	case prefetch > 64:
		return nil, &CacheSettingError{Setting: "JUICEFS_PREFETCH", reason: "must be at most 64"}
	}
	return result, nil
}

// EnableCache opts an existing deployment into persistent read-cache storage.
// Validate and prepare configuration before recording opt-in. The next host up
// applies container changes; neither cloud storage nor cache data is moved.
func EnableCache(ctx context.Context, dir string) error {
	if err := enableBoardStorage(dir); err != nil {
		return err
	}
	cfg, err := Load(dir)
	if err != nil {
		return err
	}
	if err := enableCacheStorage(ctx, dir, cfg.BoardNamespace); err != nil {
		return err
	}
	cfg.PersistentCache = true
	return writePrivateJSON(filepath.Join(dir, "host.json"), cfg)
}

func enableCacheStorage(ctx context.Context, dir, namespace string) error {
	if namespace == "" {
		return fmt.Errorf("cache requires this deployment's stable namespace")
	}
	settings, err := loadEnvironment(ctx, filepath.Join(dir, "storage.secret"))
	if err != nil {
		return err
	}
	if settings["JUICEFS_CACHE_DIR"] != "/var/cache/anton-fs" {
		return fmt.Errorf("custom cache directory cannot be replaced automatically")
	}
	if _, err := cacheSettings(settings); err != nil {
		return err
	}
	file := filepath.Join(dir, "compose.json")
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	services, _ := doc["services"].(map[string]any)
	service, _ := services["gateway"].(map[string]any)
	if service == nil {
		return fmt.Errorf("missing local gateway service")
	}
	volumes, _ := service["volumes"].([]any)
	found := false
	for _, value := range volumes {
		m, _ := value.(map[string]any)
		if m["target"] == "/var/cache/anton-fs" {
			if m["type"] != "volume" || m["source"] != "read_cache" || m["read_only"] == true {
				return fmt.Errorf("custom cache mount cannot be replaced automatically")
			}
			found = true
		}
	}
	definitions, _ := doc["volumes"].(map[string]any)
	if definitions == nil {
		definitions = map[string]any{}
	}
	expected := "swarm-cache-" + namespace
	if value, exists := definitions["read_cache"]; exists {
		d, ok := value.(map[string]any)
		if !ok || d["name"] != expected {
			return fmt.Errorf("cache volume namespace mismatch; refusing to replace existing storage")
		}
	}
	if found && definitions["read_cache"] != nil {
		return nil
	}
	if !found {
		service["volumes"] = append(volumes, map[string]any{"type": "volume", "source": "read_cache", "target": "/var/cache/anton-fs"})
	}
	definitions["read_cache"] = map[string]any{"name": expected}
	doc["volumes"] = definitions
	return writePrivateJSON(file, doc)
}
