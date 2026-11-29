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

// Package gateway authenticates mount clients and launches isolated SFTP workers.
package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"

	"golang.org/x/crypto/ssh"
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// Config is administrator-owned. User project memberships select roles from
// Projects; a remote client never supplies a Policy, role, path, or command.
type Config struct {
	Listen            string
	HostKeyFile       string
	WorkerExecutable  string
	MaxSessionSeconds int
	MaxConnections    int
	Runner            sandbox.RunnerConfig
	Users             map[string]User
	Projects          map[string]sandbox.Policy
	Board             *board.Config `json:",omitempty"`
}

type User struct {
	PublicKeys []string
	Projects   map[string][]string
}

// AccessView describes this authenticated connection's effective policy. The
// digest is a cache namespace, not a credential or a source of additional grants.
type AccessView struct {
	Version  int
	Revision string
}

type access struct {
	user, project string
	policy        sandbox.Policy
	revision      [32]byte
}

func ReadConfig(file string) (*Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return DecodeConfig(data)
}

// DecodeConfig validates a trusted policy before it is written or served.
func DecodeConfig(data []byte) (*Config, error) {
	var cfg Config
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&cfg); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("expected one JSON configuration object")
	}
	if !filepath.IsAbs(cfg.HostKeyFile) || !filepath.IsAbs(cfg.WorkerExecutable) || filepath.Clean(cfg.WorkerExecutable) != cfg.WorkerExecutable {
		return nil, fmt.Errorf("host key and sandbox worker executable must be absolute paths")
	}
	if err := cfg.Runner.Validate(); err != nil {
		return nil, err
	}
	if cfg.Listen == "" || cfg.MaxSessionSeconds < 1 || cfg.MaxSessionSeconds > 86400 || cfg.MaxConnections < 1 || cfg.MaxConnections > 4096 {
		return nil, fmt.Errorf("listen address, session lifetime (1..86400 seconds), and connection limit (1..4096) required")
	}
	if cfg.Board != nil {
		if err := cfg.Board.Validate(); err != nil {
			return nil, err
		}
		for _, project := range cfg.Projects {
			for _, root := range []string{project.Root, project.RunsRoot, project.RuntimeRoot, project.StateRoot} {
				if root == "" {
					continue
				}
				if root == cfg.Board.Directory || strings.HasPrefix(cfg.Board.Directory, strings.TrimSuffix(root, "/")+"/") || strings.HasPrefix(root, cfg.Board.Directory+"/") {
					return nil, fmt.Errorf("board storage must be separate from project data, runs, and runtimes")
				}
			}
		}
	}
	for project, p := range cfg.Projects {
		if !identifier.MatchString(project) || len(p.Agents) != 0 {
			return nil, fmt.Errorf("project %q: use Users memberships, not Policy.Agents", project)
		}
	}
	for name, user := range cfg.Users {
		if !identifier.MatchString(name) || len(user.PublicKeys) == 0 {
			return nil, fmt.Errorf("invalid user %q or missing public keys", name)
		}
		for _, line := range user.PublicKeys {
			if _, err := ParsePublicKey(line); err != nil {
				return nil, fmt.Errorf("invalid public key for user %s: %w", name, err)
			}
		}
		for name, roles := range user.Projects {
			p, ok := cfg.Projects[name]
			if !ok || len(roles) == 0 {
				return nil, fmt.Errorf("unknown project %q or empty roles", name)
			}
			for _, role := range roles {
				if _, ok := p.Roles[role]; !ok {
					return nil, fmt.Errorf("unknown role %q in project %s", role, name)
				}
			}
		}
	}
	return &cfg, nil
}

// ParsePublicKey accepts exactly one ordinary key, without authorized_keys
// options or certificates. This prototype uses explicit administrator-approved keys.
func ParsePublicKey(line string) (ssh.PublicKey, error) {
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, err
	}
	if len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("expected one public key without options")
	}
	if _, ok := key.(*ssh.Certificate); ok {
		return nil, fmt.Errorf("SSH certificates are not supported yet")
	}
	return key, nil
}

func (c *Config) authorize(login string, key ssh.PublicKey) (access, error) {
	name, project, selected := strings.Cut(login, "+")
	if !identifier.MatchString(name) || (selected && !identifier.MatchString(project)) {
		return access{}, os.ErrPermission
	}
	user, ok := c.Users[name]
	if !ok {
		return access{}, os.ErrPermission
	}
	approved := false
	for _, line := range user.PublicKeys {
		k, err := ParsePublicKey(line)
		if err == nil && bytes.Equal(k.Marshal(), key.Marshal()) {
			approved = true
		}
	}
	if !approved {
		return access{}, os.ErrPermission
	}
	a := access{user: name, project: project}
	if selected {
		roles := user.Projects[project]
		p, ok := c.Projects[project]
		if !ok || len(roles) == 0 {
			return access{}, os.ErrPermission
		}
		p.Agents = map[string][]string{name: roles}
		a.policy = p
	}
	// Detect key, membership, policy, worker, or lifetime changes during a session.
	data, err := json.Marshal(struct {
		User     User
		Policy   sandbox.Policy
		Worker   string
		Lifetime int
		Board    *board.Config
		Runner   sandbox.RunnerConfig
	}{user, a.policy, c.WorkerExecutable, c.MaxSessionSeconds, c.Board, c.Runner})
	if err != nil {
		return access{}, errors.New("cannot resolve access policy")
	}
	a.revision = sha256.Sum256(data)
	return a, nil
}
