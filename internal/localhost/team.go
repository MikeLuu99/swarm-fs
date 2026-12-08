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

package localhost

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"syscall"

	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/identity"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
	"golang.org/x/crypto/ssh"
)

const teamDirectory = "swarm-projects"

type TeamOptions struct {
	Project            string
	Writers, Reviewers []string
	Execute            bool
}

func teamNamespace(value string) bool {
	return len(value) == 32 && strings.Trim(value, "0123456789abcdef") == ""
}

func configureTeam(cfg *gateway.Config, team TeamOptions, sourceMount, namespace string) error {
	if !identity.Name.MatchString(team.Project) || len(team.Writers) == 0 {
		return fmt.Errorf("team requires a valid --project name and at least one --writer NAME=KEY.pub")
	}
	cfg.Users = make(map[string]gateway.User, len(team.Writers)+len(team.Reviewers))
	keys := make(map[string]string)
	for _, group := range []struct {
		role    string
		members []string
	}{{"writer", team.Writers}, {"reviewer", team.Reviewers}} {
		for _, member := range group.members {
			name, file, _ := strings.Cut(member, "=")
			if !identity.Name.MatchString(name) || file == "" {
				return fmt.Errorf("--%s expects NAME=KEY.pub", group.role)
			}
			if _, exists := cfg.Users[name]; exists {
				return fmt.Errorf("team member %q was listed more than once", name)
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return fmt.Errorf("read public key for %q: %w", name, err)
			}
			key, err := gateway.ParsePublicKey(string(data))
			if err != nil {
				return fmt.Errorf("expected one OpenSSH public key for %q", name)
			}
			fingerprint := ssh.FingerprintSHA256(key)
			if other, exists := keys[fingerprint]; exists {
				return fmt.Errorf("team members %q and %q must use different SSH keys", other, name)
			}
			keys[fingerprint] = name
			cfg.Users[name] = gateway.User{
				PublicKeys: []string{string(ssh.MarshalAuthorizedKey(key))},
				Projects:   map[string][]string{team.Project: {group.role}},
			}
		}
	}
	base := path.Join(sourceMount, teamDirectory, namespace)
	cfg.Projects = map[string]sandbox.Policy{
		team.Project: {
			Root: path.Join(base, "data"), RunsRoot: path.Join(base, "runs"), StateRoot: path.Join(base, "state"),
			Identity: sandbox.Identity{UID: 1000, GID: 1000},
			Limits:   sandbox.Limits{MemoryBytes: 536870912, PIDs: 128, CPUQuota: 100000},
			Roles: map[string][]sandbox.Grant{
				"writer": {
					{Path: "code", Target: "/project/code", Writable: true},
					{Path: "datasets", Target: "/project/datasets", Writable: true},
					{Path: "experiments", Target: "/project/experiments", Writable: true},
				},
				"reviewer": {{Path: "experiments", Target: "/project/experiments"}},
			},
		},
	}
	if team.Execute {
		cfg.Execution = &gateway.ExecutionConfig{
			Projects: []string{team.Project}, Roles: map[string][]string{team.Project: {"writer"}},
			MaxSeconds: 120, MaxConcurrent: 2,
		}
	}
	return nil
}

// ProvisionTeam initializes only a new deployment namespace on a verified mount.
// A preexisting namespace must have this deployment's owner marker.
func ProvisionTeam(mount, namespace string) error {
	if !teamNamespace(namespace) {
		return fmt.Errorf("invalid team deployment namespace")
	}
	volume, err := os.OpenRoot(mount)
	if err != nil {
		return err
	}
	defer func() { _ = volume.Close() }()
	if err := ensureTeamDirectory(volume, teamDirectory); err != nil {
		return err
	}
	parent, err := volume.OpenRoot(teamDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	created := parent.Mkdir(namespace, 0700)
	if created != nil && !errors.Is(created, os.ErrExist) {
		return created
	}
	if err := checkTeamDirectory(parent, namespace); err != nil {
		return err
	}
	team, err := parent.OpenRoot(namespace)
	if err != nil {
		return err
	}
	defer func() { _ = team.Close() }()
	marker := ".swarm-fs-team-" + namespace
	if created == nil {
		if err := team.Mkdir(marker, 0700); err != nil {
			return fmt.Errorf("record new team storage ownership: %w", err)
		}
	}
	if err := checkTeamDirectory(team, marker); err != nil {
		return fmt.Errorf("team namespace has no valid owner marker: %w", err)
	}
	for _, name := range []string{"data", "data/code", "data/datasets", "data/experiments", "runs", "state"} {
		if err := ensureTeamDirectory(team, name); err != nil {
			return err
		}
	}
	return nil
}

func ensureTeamDirectory(root *os.Root, name string) error {
	if err := root.Mkdir(name, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkTeamDirectory(root, name)
}

func checkTeamDirectory(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || !ok || stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("team path %q must be an operator-owned directory with no group or public write access", name)
	}
	return nil
}
