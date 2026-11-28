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

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Server exposes only project discovery and the SFTP subsystem. ConfigFile is
// re-read for authentication and periodically for active-session revocation.
type Server struct {
	ConfigFile   string
	PollInterval time.Duration
	Log          *log.Logger
}

func (s Server) Serve(ctx context.Context, listener net.Listener) error {
	defer listener.Close()
	ctx, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	cfg, err := ReadConfig(s.ConfigFile)
	if err != nil {
		return err
	}
	private, err := os.ReadFile(cfg.HostKeyFile)
	if err != nil {
		return err
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		return fmt.Errorf("load gateway host key: %w", err)
	}
	if s.PollInterval <= 0 {
		s.PollInterval = 2 * time.Second
	}
	if s.Log == nil {
		s.Log = log.New(io.Discard, "", 0)
	}
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	slots := make(chan struct{}, cfg.MaxConnections)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			running.Add(1)
			go func() {
				defer running.Done()
				defer func() { <-slots }()
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { conn.Close() })
				defer stop()
				s.connection(ctx, conn, signer)
			}()
		default:
			conn.Close()
		}
	}
}

func (s Server) connection(parent context.Context, raw net.Conn, signer ssh.Signer) {
	cfg, err := ReadConfig(s.ConfigFile)
	if err != nil {
		return
	}
	sc := &ssh.ServerConfig{MaxAuthTries: 3, PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		current, err := ReadConfig(s.ConfigFile)
		if err != nil {
			return nil, os.ErrPermission
		}
		if _, err := current.authorize(meta.User(), key); err != nil {
			return nil, os.ErrPermission
		}
		return &ssh.Permissions{Extensions: map[string]string{"key": string(key.Marshal())}}, nil
	}}
	sc.AddHostKey(signer)
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	conn, channels, requests, err := ssh.NewServerConn(raw, sc)
	if err != nil {
		return
	}
	defer conn.Close()
	raw.SetDeadline(time.Time{})
	key, err := ssh.ParsePublicKey([]byte(conn.Permissions.Extensions["key"]))
	if err != nil {
		return
	}
	cfg, err = ReadConfig(s.ConfigFile)
	if err != nil {
		return
	}
	a, err := cfg.authorize(conn.User(), key)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.MaxSessionSeconds)*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	go ssh.DiscardRequests(requests) // Reject forwarding and other global requests.
	go func() {
		ticker := time.NewTicker(s.PollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				current, err := ReadConfig(s.ConfigFile)
				if err != nil {
					cancel()
					return
				}
				next, err := current.authorize(conn.User(), key)
				if err != nil || next.revision != a.revision {
					cancel()
					return
				}
			}
		}
	}()
	s.Log.Printf("mount connection user=%s project=%s key=%s", a.user, a.project, ssh.FingerprintSHA256(key))
	defer s.Log.Printf("mount disconnected user=%s project=%s", a.user, a.project)
	var sessions sync.WaitGroup
	defer sessions.Wait()
	accepted := false
	for incoming := range channels {
		if incoming.ChannelType() != "session" || accepted {
			incoming.Reject(ssh.Prohibited, "only one filesystem session is allowed")
			continue
		}
		ch, reqs, err := incoming.Accept()
		if err != nil {
			continue
		}
		accepted = true
		sessions.Add(1)
		go func() {
			defer sessions.Done()
			defer ch.Close()
			s.session(ctx, cfg, a, ch, reqs)
		}()
	}
	cancel()
}

func (s Server) session(ctx context.Context, cfg *Config, a access, ch ssh.Channel, requests <-chan *ssh.Request) {
	for req := range requests {
		var payload struct{ Value string }
		if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
			req.Reply(false, nil)
			continue
		}
		switch {
		case req.Type == "exec" && payload.Value == "projects" && a.project == "":
			req.Reply(true, nil)
			projects := make([]string, 0, len(cfg.Users[a.user].Projects))
			for project := range cfg.Users[a.user].Projects {
				projects = append(projects, project)
			}
			sort.Strings(projects)
			err := json.NewEncoder(ch).Encode(projects)
			sendExit(ch, err)
			return
		case req.Type == "subsystem" && payload.Value == "sftp" && a.project != "":
			command := []string{cfg.WorkerExecutable, "sftp-worker"}
			for _, role := range a.policy.Agents[a.user] {
				for _, grant := range a.policy.Roles[role] {
					if grant.Target == "/project" {
						command = append(command, ".")
					} else if strings.HasPrefix(grant.Target, "/project/") {
						command = append(command, strings.TrimPrefix(grant.Target, "/project/"))
					}
				}
			}
			// Policies can repeat an identical grant through multiple roles.
			seen := map[string]bool{}
			unique := command[:2]
			for _, grant := range command[2:] {
				if !seen[grant] {
					unique = append(unique, grant)
					seen[grant] = true
				}
			}
			spec, dir, err := a.policy.Prepare(a.user, unique)
			if err != nil {
				req.Reply(false, nil)
				s.Log.Printf("mount setup failed user=%s project=%s run=%s: %v", a.user, a.project, dir, err)
				return
			}
			req.Reply(true, nil)
			s.Log.Printf("mount session user=%s project=%s run=%s", a.user, a.project, dir)
			err = cfg.Runner.RunWithInput(ctx, spec, ch, ch, ch.Stderr())
			if err != nil {
				s.Log.Printf("mount session failed user=%s project=%s: %v", a.user, a.project, err)
				io.WriteString(ch.Stderr(), "anton-fs: mount session ended; contact the administrator if unexpected\n")
			}
			sendExit(ch, err)
			return
		default:
			req.Reply(false, nil)
		}
	}
}

func sendExit(ch ssh.Channel, err error) {
	var status uint32
	if err != nil && !errors.Is(err, io.EOF) {
		status = 1
	}
	ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
	ch.CloseWrite()
}
