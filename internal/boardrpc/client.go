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

// Package boardrpc is the private, storage-independent board service transport.
// The Unix socket is accessible only to trusted local controller/admin processes.
package boardrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

const DefaultSocket = "/run/anton-fs/board.sock"
const MaxEnvelopeBytes = protocol.MaxBoardRequestBytes + 8192

// Principal is asserted by a trusted gateway, never copied from agent tool args.
// The board service independently checks current key and project membership.
type Principal struct {
	User      string
	Project   string
	PublicKey string
	Admin     bool `json:",omitempty"`
}

type Envelope struct {
	Principal Principal
	Request   protocol.BoardRequest
}

type AdminRequest struct {
	Project string
	Request protocol.BoardRequest
}

func SocketForConfig(file string) (string, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var cfg struct {
		BoardServiceSocket string
		BoardEnabled       *bool
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", err
	}
	if cfg.BoardEnabled != nil && !*cfg.BoardEnabled {
		return "", fmt.Errorf("message board is disabled")
	}
	socket := cfg.BoardServiceSocket
	if socket == "" {
		socket = DefaultSocket
	}
	if err := ValidateSocket(socket); err != nil {
		return "", err
	}
	return socket, nil
}

func Call(ctx context.Context, socket string, input Envelope) (protocol.BoardResponse, error) {
	var result protocol.BoardResponse
	data, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	if len(data) > MaxEnvelopeBytes {
		return result, fmt.Errorf("board request exceeds limit")
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://board/rpc", bytes.NewReader(data))
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Transport: transport, Timeout: 35 * time.Second}).Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, fmt.Errorf("board service unavailable")
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(response.Body, (16<<20)+1))
	if err != nil || len(payload) > 16<<20 || json.Unmarshal(payload, &result) != nil {
		return result, fmt.Errorf("invalid board service response")
	}
	if result.Error != "" {
		return result, errors.New(result.Error)
	}
	if response.StatusCode != http.StatusOK {
		return result, fmt.Errorf("board service request failed")
	}
	return result, nil
}

func Admin(ctx context.Context, file string, input AdminRequest) (protocol.BoardResponse, error) {
	socket, err := SocketForConfig(file)
	if err != nil {
		return protocol.BoardResponse{}, err
	}
	return Call(ctx, socket, Envelope{Principal: Principal{User: "local-admin", Project: input.Project, Admin: true}, Request: input.Request})
}

func ValidateSocket(socket string) error {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || socket == "/" {
		return fmt.Errorf("board service socket must be a clean absolute path")
	}
	return nil
}
