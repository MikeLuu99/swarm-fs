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
	"sync/atomic"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/telemetry"
	"golang.org/x/crypto/ssh"
)

// Server exposes project discovery, structured board RPC, and SFTP. ConfigFile is
// read for authentication, SFTP request admission, and active-session revocation.
type Server struct {
	ConfigFile string
	// CgroupParent pins a worker's provisioned delegation across policy reloads.
	// It is set only by the trusted launcher, never by an SSH client.
	CgroupParent string
	PollInterval time.Duration
	Log          *log.Logger
	executions   *executionSlots
	identities   *identitySlots
	runs         *runDirs
	traceWorker  func() *telemetry.Worker
	tracePending *traceDeliveries
}

func (s Server) readConfig() (*Config, error) {
	data, err := os.ReadFile(s.ConfigFile)
	if err != nil {
		return nil, err
	}
	return s.decodeConfig(data)
}

func (s Server) decodeConfig(data []byte) (*Config, error) {
	cfg, err := decodeFilesystemConfig(data)
	if err != nil {
		return nil, err
	}
	if s.CgroupParent != "" {
		cfg.Runner.CgroupParent = s.CgroupParent
		if err := cfg.Runner.Validate(); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

func (s Server) Serve(ctx context.Context, listener net.Listener) error {
	defer func() { _ = listener.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	cfg, err := s.readConfig()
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
	s.executions = &executionSlots{}
	s.identities = &identitySlots{}
	s.runs = &runDirs{}
	// Remove expired run directories now and on every later interval.
	go s.expireRunsLoop(ctx)
	s.traceWorker = sync.OnceValue(func() *telemetry.Worker { return telemetry.NewWorker(ctx, s.Log) })
	s.tracePending = &traceDeliveries{}
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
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
				defer func() { _ = conn.Close() }()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				s.connection(ctx, conn, signer)
			}()
		default:
			_ = conn.Close()
		}
	}
}

func (s Server) connection(parent context.Context, raw net.Conn, signer ssh.Signer) {
	if _, err := s.readConfig(); err != nil {
		return
	}
	sc := &ssh.ServerConfig{MaxAuthTries: 3, PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		current, err := s.readConfig()
		if err != nil {
			return nil, os.ErrPermission
		}
		if _, err := current.authorize(meta.User(), key); err != nil {
			return nil, os.ErrPermission
		}
		return &ssh.Permissions{Extensions: map[string]string{"key": string(key.Marshal())}}, nil
	}}
	sc.AddHostKey(signer)
	if err := raw.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}
	conn, channels, requests, err := ssh.NewServerConn(raw, sc)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	if err := raw.SetDeadline(time.Time{}); err != nil {
		return
	}
	key, err := ssh.ParsePublicKey([]byte(conn.Permissions.Extensions["key"]))
	if err != nil {
		return
	}
	cfg, err := s.readConfig()
	if err != nil {
		return
	}
	a, err := cfg.authorize(conn.User(), key)
	if err != nil {
		return
	}
	// Unauthenticated handshakes use only the gateway-wide cap. A limit per
	// identity keeps one user from holding every connection.
	if !s.identities.acquire(a.user, cfg.MaxConnectionsPerIdentity) {
		// The SSH library has no server-side disconnect message; the log
		// explains a closure that the client sees right after authentication.
		s.Log.Printf("connection refused user=%s: identity connection limit", a.user)
		return
	}
	defer s.identities.release(a.user)
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.MaxSessionSeconds)*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	var filesystemBound, executionBound atomic.Bool
	go ssh.DiscardRequests(requests) // Reject forwarding and other global requests.
	go func() {
		ticker := time.NewTicker(s.PollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				current, err := s.readConfig()
				if err != nil {
					s.Log.Printf("mount policy unavailable user=%s project=%s; revoking session", a.user, a.project)
					cancel()
					return
				}
				next, err := current.authorize(conn.User(), key)
				if err != nil || (filesystemBound.Load() && next.revision != a.revision) ||
					(executionBound.Load() && next.execution != a.execution) || current.MaxSessionSeconds != cfg.MaxSessionSeconds {
					s.Log.Printf("mount authorization changed user=%s project=%s; revoking session", a.user, a.project)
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
			_ = incoming.Reject(ssh.Prohibited, "only one filesystem session is allowed")
			continue
		}
		if _, err := s.sessionIdentity(a, key); err != nil || ctx.Err() != nil {
			_ = incoming.Reject(ssh.Prohibited, "session authorization expired")
			break
		}
		ch, reqs, err := incoming.Accept()
		if err != nil {
			continue
		}
		accepted = true
		sessions.Add(1)
		go func() {
			defer sessions.Done()
			defer func() { _ = ch.Close() }()
			s.session(ctx, cancel, a, key, ch, reqs, &filesystemBound, &executionBound)
		}()
	}
	cancel()
}

// sessionConfig rejects requests admitted under an obsolete login snapshot.
// Polling still cancels running workers, but must not authorize new operations.
func (s Server) sessionConfig(a access, key ssh.PublicKey) (*Config, error) {
	cfg, err := s.readConfig()
	if err != nil {
		return nil, os.ErrPermission
	}
	if err := cfg.checkRevision(a, key); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (cfg *Config) checkRevision(a access, key ssh.PublicKey) error {
	login := a.user
	if a.project != "" {
		login += "+" + a.project
	}
	current, err := cfg.authorize(login, key)
	if err != nil || current.revision != a.revision {
		return os.ErrPermission
	}
	return nil
}

// sessionIdentity checks current shared identity/membership without binding a
// board request to the filesystem view's revision.
func (s Server) sessionIdentity(a access, key ssh.PublicKey) (*Config, error) {
	cfg, err := s.readConfig()
	if err != nil {
		return nil, os.ErrPermission
	}
	login := a.user
	if a.project != "" {
		login += "+" + a.project
	}
	if _, err := cfg.authorize(login, key); err != nil {
		return nil, os.ErrPermission
	}
	return cfg, nil
}

func (s Server) session(ctx context.Context, cancel context.CancelFunc, a access, key ssh.PublicKey, ch ssh.Channel, requests <-chan *ssh.Request, filesystemBound, executionBound *atomic.Bool) {
	for req := range requests {
		var payload struct{ Value string }
		if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
			if err := req.Reply(false, nil); err != nil {
				return
			}
			continue
		}
		var cfg *Config
		var err error
		fileRequest := (req.Type == "subsystem" && (payload.Value == "sftp" || payload.Value == "sftp-views")) || (req.Type == "exec" && (payload.Value == "run" || payload.Value == "publish" || payload.Value == "trace" || payload.Value == "watch-access" || payload.Value == "projects"))
		if fileRequest {
			filesystemBound.Store(true)
			cfg, err = s.sessionConfig(a, key)
		} else {
			cfg, err = s.sessionIdentity(a, key)
		}
		if err != nil || ctx.Err() != nil {
			_ = req.Reply(false, nil)
			return
		}
		switch {
		case req.Type == "exec" && payload.Value == "run" && a.project != "":
			executionBound.Store(true)
			if err := req.Reply(true, nil); err != nil {
				return
			}
			s.execute(ctx, a, key, ch)
			return
		case req.Type == "exec" && payload.Value == "publish" && a.project != "":
			if err := req.Reply(true, nil); err != nil {
				return
			}
			s.publish(ctx, a, key, ch)
			return
		case req.Type == "exec" && payload.Value == "trace" && a.project != "":
			if err := req.Reply(true, nil); err != nil {
				return
			}
			s.traceRPC(ctx, a, key, ch)
			return
		case req.Type == "exec" && payload.Value == "watch-access" && a.project != "":
			if err := req.Reply(true, nil); err != nil {
				return
			}
			if err := json.NewEncoder(ch).Encode(AccessView{Version: 1, Revision: fmt.Sprintf("%x", a.revision)}); err != nil {
				return
			}
			// The existing policy watcher closes this connection on change,
			// revocation, invalid configuration, expiry, or server shutdown.
			<-ctx.Done()
			return
		case req.Type == "exec" && payload.Value == "board" && a.project != "":
			if err := req.Reply(true, nil); err != nil {
				return
			}
			s.board(ctx, a, key, ch)
			return
		case req.Type == "exec" && payload.Value == "projects" && a.project == "":
			if err := req.Reply(true, nil); err != nil {
				return
			}
			projects := make([]string, 0, len(cfg.Users[a.user].Projects))
			for project := range cfg.Users[a.user].Projects {
				projects = append(projects, project)
			}
			sort.Strings(projects)
			err := json.NewEncoder(ch).Encode(projects)
			sendExit(ch, err)
			return
		case req.Type == "subsystem" && (payload.Value == "sftp" || payload.Value == "sftp-views") && a.project != "":
			command := []string{cfg.WorkerExecutable, "sftp-worker"}
			if payload.Value == "sftp-views" {
				command = append(command, "--view-revision", fmt.Sprintf("%x", a.revision))
			}
			command = append(command, "--")
			grantStart := len(command)
			for _, role := range a.policy.Agents[a.user] {
				for _, grant := range a.policy.Roles[role] {
					if grant.Target == "/project" {
						command = append(command, ".")
					} else if strings.HasPrefix(grant.Target, "/project/") {
						command = append(command, strings.TrimPrefix(grant.Target, "/project/"))
					}
				}
			}
			if a.policy.StateRoot != "" {
				command = append(command, "state")
			}
			// Policies can repeat an identical grant through multiple roles.
			seen := map[string]bool{}
			unique := command[:grantStart]
			for _, grant := range command[grantStart:] {
				if !seen[grant] {
					unique = append(unique, grant)
					seen[grant] = true
				}
			}
			spec, err := a.policy.PrepareWorker(a.user, unique)
			if err != nil {
				if err := req.Reply(false, nil); err != nil {
					return
				}
				s.Log.Printf("mount setup failed user=%s project=%s: %v", a.user, a.project, err)
				return
			}
			if _, err := s.sessionConfig(a, key); err != nil || ctx.Err() != nil {
				_ = req.Reply(false, nil)
				return
			}
			if err := req.Reply(true, nil); err != nil {
				return
			}
			s.Log.Printf("mount session user=%s project=%s", a.user, a.project)
			input := &sftpInput{
				source: ch,
				check:  s.sftpPolicyCheck(ctx, a, key),
				reject: cancel,
			}
			err = cfg.Runner.RunWorker(ctx, spec, input, ch, ch.Stderr())
			if err != nil {
				s.Log.Printf("mount session failed user=%s project=%s: %v", a.user, a.project, err)
				_, _ = io.WriteString(ch.Stderr(), "swarm-fs: mount session ended; contact the administrator if unexpected\n")
			}
			sendExit(ch, err)
			return
		default:
			if err := req.Reply(false, nil); err != nil {
				return
			}
		}
	}
}

func sendExit(ch ssh.Channel, err error) {
	var status uint32
	if err != nil && !errors.Is(err, io.EOF) {
		status = 1
	}
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
	_ = ch.CloseWrite()
}
