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
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strconv"

	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
	"golang.org/x/crypto/ssh"
)

func configureDemo(cfg *gateway.Config, files map[string][]byte) error {
	cfg.Users = make(map[string]gateway.User, 2)
	for _, name := range []string{"writer", "reviewer"} {
		key, err := hostKey("")
		if err != nil {
			return err
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			return err
		}
		files[name+"_key.secret"] = key
		cfg.Users[name] = gateway.User{
			PublicKeys: []string{string(ssh.MarshalAuthorizedKey(signer.PublicKey()))},
			Projects:   map[string][]string{"lab": {name}},
		}
	}
	inputs := []sandbox.Grant{
		{Path: "code", Target: "/project/code"},
		{Path: "datasets", Target: "/project/datasets"},
	}
	cfg.Projects = map[string]sandbox.Policy{
		"lab": {
			Root: "/srv/juicefs/lab", RunsRoot: "/srv/juicefs/task-runs",
			Identity: sandbox.Identity{UID: 1000, GID: 1000},
			Limits:   sandbox.Limits{MemoryBytes: 536870912, PIDs: 128, CPUQuota: 100000},
			Roles: map[string][]sandbox.Grant{
				"writer":   append(append([]sandbox.Grant(nil), inputs...), sandbox.Grant{Path: "experiments", Target: "/project/experiments", Writable: true}),
				"reviewer": {{Path: "experiments", Target: "/project/experiments"}},
			},
		},
	}
	cfg.Execution = &gateway.ExecutionConfig{Projects: []string{"lab"}, MaxSeconds: 120, MaxConcurrent: 2}
	return nil
}

func writeDemoProfiles(files map[string][]byte, dir string, port int, hostPublicKey []byte) error {
	for _, name := range []string{"writer", "reviewer"} {
		data, err := json.MarshalIndent(mountclient.Profile{
			Server:       net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
			User:         name,
			IdentityFile: filepath.Join(dir, name+"_key.secret"),
			HostKey:      string(hostPublicKey),
		}, "", "  ")
		if err != nil {
			return fmt.Errorf("encode demo profile: %w", err)
		}
		files[name+".json"] = append(data, '\n')
	}
	return nil
}
