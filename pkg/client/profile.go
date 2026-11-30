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

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// FromProfile loads the same pinned SSH profile as swarm-fs login. Encrypted
// identities must already be unlocked in SSH_AUTH_SOCK. For other authentication
// setups use New with caller-supplied ssh.AuthMethods.
func FromProfile(ctx context.Context, file, project string) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var p struct{ Server, User, IdentityFile, HostKey string }
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	host, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(p.HostKey))
	if err != nil {
		return nil, err
	}
	if len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("expected one pinned host key without options")
	}
	key, err := os.ReadFile(p.IdentityFile)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(key)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if missing.PublicKey == nil {
			return nil, fmt.Errorf("encrypted key format needs a caller-supplied signer; use client.New")
		}
		// Authentication is performed later; return a callback which opens a
		// fresh agent connection for each signature rather than retaining one.
		signer = &agentSigner{key: missing.PublicKey}
	} else if err != nil {
		return nil, err
	}
	return New(Config{Server: p.Server, User: p.User, Project: project, HostKey: host, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}})
}

type agentSigner struct{ key ssh.PublicKey }

func (s *agentSigner) PublicKey() ssh.PublicKey { return s.key }
func (s *agentSigner) Sign(random io.Reader, data []byte) (*ssh.Signature, error) {
	return s.SignWithAlgorithm(random, data, "")
}

func (s *agentSigner) SignWithAlgorithm(_ io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	conn, err := net.DialTimeout("unix", os.Getenv("SSH_AUTH_SOCK"), 10*time.Second)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return nil, err
	}
	var flags agent.SignatureFlags
	switch algorithm {
	case ssh.KeyAlgoRSASHA256:
		flags = agent.SignatureFlagRsaSha256
	case ssh.KeyAlgoRSASHA512:
		flags = agent.SignatureFlagRsaSha512
	}
	return agent.NewClient(conn).SignWithFlags(s.key, data, flags)
}
