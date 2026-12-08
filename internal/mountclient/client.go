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

// Package mountclient connects local SSHFS mounts to an authenticated gateway.
package mountclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type Profile struct {
	Server       string
	User         string
	IdentityFile string
	HostKey      string
}

func DefaultProfile() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "anton-fs", "client.json"), nil
}

func (p Profile) validate() error {
	host, port, err := net.SplitHostPort(p.Server)
	if err != nil || host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, "\"\\$%\n\r\x00 \t") {
		return fmt.Errorf("server must be a hostname or IP with an explicit port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("invalid server port")
	}
	if !identifier.MatchString(p.User) {
		return fmt.Errorf("invalid user name")
	}
	if !filepath.IsAbs(p.IdentityFile) || strings.ContainsAny(p.IdentityFile, "\"\\$%\n\r\x00") {
		return fmt.Errorf("identity must be an absolute path without SSH configuration expansion characters")
	}
	if _, err := gateway.ParsePublicKey(p.HostKey); err != nil {
		return fmt.Errorf("invalid pinned host key: %w", err)
	}
	return nil
}

// Login verifies the pinned host identity and authenticates before saving a
// profile. Private keys remain in their original file or the user's SSH agent.
func Login(ctx context.Context, profileFile string, p Profile, stderr io.Writer) ([]string, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	projects, err := Projects(ctx, p, stderr)
	if err != nil {
		return nil, fmt.Errorf("login failed: %w", err)
	}
	dir := filepath.Dir(profileFile)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".anton-fs-profile-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(p)
	err = errors.Join(err, f.Close())
	if err != nil {
		return nil, err
	}
	if err := os.Rename(f.Name(), profileFile); err != nil {
		return nil, err
	}
	return projects, nil
}

func Load(file string) (Profile, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	if err := json.Unmarshal(data, &p); err != nil {
		return p, err
	}
	return p, p.validate()
}

func sshConfig(p Profile) (string, func(), error) {
	if err := p.validate(); err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "anton-fs-ssh-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if strings.ContainsAny(dir, "\"\\$%\n\r\x00") {
		cleanup()
		return "", nil, fmt.Errorf("temporary directory contains SSH configuration expansion characters")
	}
	host, port, _ := net.SplitHostPort(p.Server)
	key, _ := gateway.ParsePublicKey(p.HostKey)
	hosts := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(hosts, []byte(knownhosts.Line([]string{"anton-fs"}, key)+"\n"), 0600); err != nil {
		cleanup()
		return "", nil, err
	}
	config := fmt.Sprintf(`Host anton-fs
    HostName "%s"
    Port %s
    User %s
    IdentityFile "%s"
    IdentitiesOnly yes
    HostKeyAlias anton-fs
    UserKnownHostsFile "%s"
    GlobalKnownHostsFile /dev/null
    StrictHostKeyChecking yes
    BatchMode yes
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    ClearAllForwardings yes
    ForwardAgent no
    RequestTTY no
    ConnectTimeout 10
    ServerAliveInterval 15
    ServerAliveCountMax 3
`, host, port, p.User, p.IdentityFile, hosts)
	file := filepath.Join(dir, "ssh_config")
	if err := os.WriteFile(file, []byte(config), 0600); err != nil {
		cleanup()
		return "", nil, err
	}
	return file, cleanup, nil
}

func Projects(ctx context.Context, p Profile, stderr io.Writer) ([]string, error) {
	file, cleanup, err := sshConfig(p)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	cmd := exec.CommandContext(ctx, "ssh", "-F", file, "anton-fs", "projects")
	cmd.Stderr = stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var projects []string
	if err := json.Unmarshal(output, &projects); err != nil {
		return nil, fmt.Errorf("invalid project response: %w", err)
	}
	for _, project := range projects {
		if !identifier.MatchString(project) {
			return nil, fmt.Errorf("invalid project in server response")
		}
	}
	return projects, nil
}

// Board uses the existing pinned SSH identity. The server derives the author
// and project membership; the JSON request cannot select either identity.
func Board(ctx context.Context, p Profile, project string, request protocol.BoardRequest, stderr io.Writer) (protocol.BoardResponse, error) {
	if !identifier.MatchString(project) {
		return protocol.BoardResponse{}, fmt.Errorf("invalid project")
	}
	file, cleanup, err := sshConfig(p)
	if err != nil {
		return protocol.BoardResponse{}, err
	}
	defer cleanup()
	data, err := json.Marshal(request)
	if err != nil {
		return protocol.BoardResponse{}, err
	}
	cmd := exec.CommandContext(ctx, "ssh", "-F", file, "-l", p.User+"+"+project, "anton-fs", "board")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stderr = stderr
	output, err := cmd.Output()
	if err != nil {
		return protocol.BoardResponse{}, fmt.Errorf("board RPC failed: %w", err)
	}
	var response protocol.BoardResponse
	if err := json.Unmarshal(output, &response); err != nil {
		return response, fmt.Errorf("invalid board response")
	}
	if response.Error != "" {
		return response, errors.New(response.Error)
	}
	return response, nil
}

func mountArgs(p Profile, project, config, mountpoint, backend string) []string {
	args := []string{"-f", "-F", config,
		// The gateway revokes the entire worker when authorization changes.
		// Reconnect authenticates again and constructs a new restricted view
		// while preserving the local mount. SSHFS invalidates old remote handles.
		"-o", "reconnect",
		"-o", "idmap=user",
		"-o", "cache=no", "-o", "attr_timeout=0", "-o", "entry_timeout=0", "-o", "negative_timeout=0",
		// Metadata timeouts alone do not disable kernel data caching or SSHFS
		// readahead. Those can satisfy I/O on a handle whose grant was revoked.
		"-o", "direct_io", "-o", "no_readahead",
		"-o", "sshfs_sync"}
	if runtime.GOOS == "darwin" {
		args = append(args, "-o", "volname=anton")
	}
	if backend != "" {
		args = append(args, "-o", "backend="+backend)
	}
	if backend == "fskit" {
		args = append(args, "-o", "sftp_server=sftp-views", "-o", "nobrowse")
	}
	return append(args, p.User+"+"+project+"@anton-fs:/", mountpoint)
}

// CheckDependencies checks the client tools without connecting or mounting.
// OS extension approval and actual FUSE availability require a real mount.
func CheckDependencies(ctx context.Context, backend string) error {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return fmt.Errorf("mount currently supports Linux and macOS")
	}
	if backend != "" && (backend != "fskit" || runtime.GOOS != "darwin") {
		return fmt.Errorf("mount backend must be empty (platform default), or fskit on macOS")
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return fmt.Errorf("install the OpenSSH client first: %w", err)
	}
	if _, err := exec.LookPath("sshfs"); err != nil {
		return fmt.Errorf("install SSHFS and the platform's FUSE component first: %w", err)
	}
	if backend == "fskit" {
		output, err := exec.CommandContext(ctx, "sshfs", "--version").CombinedOutput()
		if err != nil {
			return fmt.Errorf("check SSHFS version: %w", err)
		}
		var major, minor, patch, parsed int
		for _, line := range strings.Split(string(output), "\n") {
			if strings.HasPrefix(line, "SSHFS version ") {
				parsed, _ = fmt.Sscanf(line, "SSHFS version %d.%d.%d", &major, &minor, &patch)
				break
			}
		}
		// Earlier releases mishandle directory offsets requested by FSKit,
		// making an already listed directory appear empty on later reads.
		if parsed != 3 || major < 3 || (major == 3 && minor < 7) || (major == 3 && minor == 7 && patch < 7) {
			return fmt.Errorf("FSKit requires SSHFS 3.7.7 or newer for reliable directory listings; install gromgit/fuse/sshfs-mac and ensure its bin directory precedes older SSHFS installations on PATH")
		}
	}
	return nil
}

// CheckMountHost checks local FUSE prerequisites for the CLI without mounting.
func CheckMountHost() error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if _, err := exec.LookPath("fusermount3"); err != nil {
		return fmt.Errorf("fusermount3 is missing; install FUSE 3 so swarm-fs can unmount cleanly")
	}
	info, err := os.Stat("/dev/fuse")
	if err != nil {
		return fmt.Errorf("FUSE device /dev/fuse is unavailable; enable FUSE on the host or expose the device to the container: %w", err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("/dev/fuse is not a character device; expose the host FUSE device to the container")
	}
	return nil
}

// Mount stays in the foreground until unmounted or interrupted. Reconnects use
// fresh gateway authorization; old handles and interrupted I/O are not replayed.
func Mount(ctx context.Context, p Profile, project, mountpoint, backend string, stdout, stderr io.Writer) error {
	if err := CheckDependencies(ctx, backend); err != nil {
		return err
	}
	if !identifier.MatchString(project) {
		return fmt.Errorf("invalid project name")
	}
	projects, err := Projects(ctx, p, stderr)
	if err != nil {
		return err
	}
	allowed := false
	for _, name := range projects {
		if name == project {
			allowed = true
		}
	}
	if !allowed {
		return fmt.Errorf("project is not available to this user")
	}
	mountpoint, err = filepath.Abs(mountpoint)
	if err != nil || mountpoint == string(filepath.Separator) {
		return fmt.Errorf("choose a directory other than the filesystem root")
	}
	if err := os.MkdirAll(mountpoint, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(mountpoint)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("mountpoint must be a real directory")
	}
	files, err := os.ReadDir(mountpoint)
	if err != nil {
		return err
	}
	if len(files) != 0 {
		return fmt.Errorf("mountpoint must be empty")
	}
	config, cleanup, err := sshConfig(p)
	if err != nil {
		return err
	}
	defer cleanup()
	if backend == "fskit" {
		_, _ = fmt.Fprintln(stderr, "warning: FSKit can retain file data locally. Reopen files after permission changes and check write and close errors.")
		if err := mountViews(ctx, p, project, mountpoint, config, stdout, stderr); err != nil {
			return fmt.Errorf("FSKit mount failed. If macFUSE reports a disabled extension, enable it in System Settings → General → Login Items & Extensions → File System Extensions: %w", err)
		}
		return nil
	}
	if runtime.GOOS == "darwin" {
		_, _ = fmt.Fprintln(stderr, "warning: the default macFUSE backend may need system software approval in Privacy & Security and a restart.")
	}
	cmd := exec.CommandContext(ctx, "sshfs", mountArgs(p, project, config, mountpoint, backend)...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Cancel = func() error {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := Unmount(stop, mountpoint, stderr); err != nil {
			return errors.Join(err, cmd.Process.Kill())
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() == nil {
			return fmt.Errorf("SSHFS failed to mount %q. Run swarm-fs doctor --mount and check the SSHFS output above: %w", mountpoint, err)
		}
		return err
	}
	return nil
}

func Unmount(ctx context.Context, mountpoint string, stderr io.Writer) error {
	p, err := filepath.Abs(mountpoint)
	if err != nil || p == string(filepath.Separator) {
		return fmt.Errorf("invalid mountpoint")
	}
	if physical, managed, err := managedMountpoint(p); err != nil {
		return err
	} else if managed {
		p = physical
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		cmd = exec.CommandContext(ctx, "fusermount3", "-u", p)
	case "darwin":
		cmd = exec.CommandContext(ctx, "/sbin/umount", p)
	default:
		return fmt.Errorf("unmount currently supports Linux and macOS")
	}
	cmd.Stderr = stderr
	return cmd.Run()
}

// HostKeyText normalizes a public host key without ever accepting it from an
// unauthenticated network connection. The administrator supplies this file.
func HostKeyText(file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	key, err := gateway.ParsePublicKey(string(data))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), nil
}
