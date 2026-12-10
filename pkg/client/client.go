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

// Package client provides mount-free access for applications and agent harnesses.
// All file and board permissions are enforced by the gateway, using the same
// identity and logical paths as SSHFS. This package never executes guest code locally.
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Config selects a pinned gateway and the caller's project. Auth may use private
// key signers, an SSH agent, or another supported SSH authentication method.
// The server chooses roles and host paths from its trusted policy.
type Config struct {
	Server  string
	User    string
	Project string
	HostKey ssh.PublicKey
	Auth    []ssh.AuthMethod
}

type Client struct{ config Config }

type BoardRequest = protocol.BoardRequest
type BoardResponse = protocol.BoardResponse
type RunRequest = protocol.RunRequest
type RunResult = protocol.RunResult

type traceContextKey struct{}

// WithTrace correlates native calls with an existing trace episode.
func WithTrace(ctx context.Context, link protocol.TraceLink) context.Context {
	return context.WithValue(ctx, traceContextKey{}, link)
}

func (c *Client) Trace(ctx context.Context, request protocol.TraceRequest) (protocol.TraceResponse, error) {
	var response protocol.TraceResponse
	if err := request.Validate(); err != nil {
		return response, err
	}
	_, err := c.rpc(ctx, "trace", request, &response)
	if err == nil && response.Error != "" {
		err = &TraceError{Code: response.Error}
	}
	return response, err
}

type TraceError struct{ Code string }

func (e *TraceError) Error() string { return "trace: " + e.Code }

// TraceScope binds a private replay queue to one pinned server and principal.
func (c *Client) TraceScope() string {
	cfg := c.config
	return fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.Server+"\x00"+cfg.User+"\x00"+
		cfg.Project+"\x00"+ssh.FingerprintSHA256(cfg.HostKey))))
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// New validates connection settings. Each operation authenticates a fresh
// connection so no idle filesystem worker is reserved between calls.
func New(cfg Config) (*Client, error) {
	if _, _, err := net.SplitHostPort(cfg.Server); err != nil {
		return nil, fmt.Errorf("server requires host:port")
	}
	if !identifier.MatchString(cfg.User) || !identifier.MatchString(cfg.Project) || cfg.HostKey == nil || len(cfg.Auth) == 0 {
		return nil, fmt.Errorf("user, project, pinned host key, and authentication are required")
	}
	cfg.Auth = append([]ssh.AuthMethod(nil), cfg.Auth...)
	return &Client{config: cfg}, nil
}

func (c *Client) withSSH(ctx context.Context, fn func(*ssh.Client) error) error {
	cfg := c.config
	raw, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", cfg.Server)
	if err != nil {
		return err
	}
	defer func() { _ = raw.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := raw.SetDeadline(deadline); err != nil {
		return err
	}
	conn, channels, requests, err := ssh.NewClientConn(raw, cfg.Server, &ssh.ClientConfig{
		User: cfg.User + "+" + cfg.Project, Auth: cfg.Auth, HostKeyCallback: ssh.FixedHostKey(cfg.HostKey),
	})
	if err != nil {
		return err
	}
	remote := ssh.NewClient(conn, channels, requests)
	defer func() { _ = remote.Close() }()
	if err := raw.SetDeadline(time.Time{}); err != nil {
		return err
	}
	err = fn(remote)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// WithFiles groups filesystem work in one authenticated SFTP session, avoiding
// a handshake per operation. Handles must be closed before the callback returns.
// Cancellation closes the connection. A policy change ends the session; callers
// can start a new operation to authenticate against the current policy.
func (c *Client) WithFiles(ctx context.Context, fn func(*sftp.Client) error) error {
	return c.withSSH(ctx, func(remote *ssh.Client) error {
		files, err := sftp.NewClient(remote)
		if err != nil {
			return err
		}
		defer func() { _ = files.Close() }()
		return fn(files)
	})
}

// ReadFile reads at most maxBytes; use WithFiles for streaming or large files.
func (c *Client) ReadFile(ctx context.Context, name string, maxBytes int64) ([]byte, error) {
	if maxBytes < 1 || maxBytes >= 1<<62 {
		return nil, fmt.Errorf("positive bounded read size required")
	}
	var data []byte
	err := c.WithFiles(ctx, func(files *sftp.Client) error {
		var err error
		data, err = readFile(files, name, maxBytes)
		return err
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

const (
	MaxReadBatchPaths = 64
	MaxReadBatchBytes = 1 << 20
)

// ValidateReadBatch checks limits and paths in the remote SFTP view before connecting.
func ValidateReadBatch(names []string, maxBytes int64) error {
	if len(names) == 0 || len(names) > MaxReadBatchPaths || maxBytes < 1 || maxBytes > MaxReadBatchBytes {
		return fmt.Errorf("batch requires 1..%d paths and a total byte limit of 1..%d", MaxReadBatchPaths, MaxReadBatchBytes)
	}
	for _, name := range names {
		if len(name) > 4096 || !utf8.ValidString(name) || strings.ContainsRune(name, 0) || !path.IsAbs(name) || path.Clean(name) != name {
			return fmt.Errorf("batch paths must be clean absolute paths in the remote SFTP view")
		}
	}
	return nil
}

// ReadFiles reads files in input order using one authorized SFTP session. The
// total returned bytes are limited to maxBytes. Any failure discards the batch.
func (c *Client) ReadFiles(ctx context.Context, names []string, maxBytes int64) ([][]byte, error) {
	if err := ValidateReadBatch(names, maxBytes); err != nil {
		return nil, err
	}
	data := make([][]byte, len(names))
	err := c.WithFiles(ctx, func(files *sftp.Client) error {
		remaining := maxBytes
		for i, name := range names {
			content, err := readFile(files, name, remaining)
			if err != nil {
				return fmt.Errorf("read %q: %w", name, err)
			}
			data[i] = content
			remaining -= int64(len(content))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func readFile(files *sftp.Client, name string, maxBytes int64) ([]byte, error) {
	file, err := files.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err == nil && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds read limit; use streaming")
	}
	return data, err
}

// WriteFile creates or truncates a permitted file. An error may leave a partial
// write; it is never retried automatically. Use WithFiles for explicit staging.
func (c *Client) WriteFile(ctx context.Context, name string, data []byte) error {
	return c.WriteFileFrom(ctx, name, bytes.NewReader(data))
}

// WriteFileFrom streams a file through an authorized SFTP session. The caller
// owns the reader and must unblock it on cancellation if it can block.
func (c *Client) WriteFileFrom(ctx context.Context, name string, source io.Reader) error {
	return c.WithFiles(ctx, func(files *sftp.Client) error {
		file, err := files.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY)
		if err != nil {
			return err
		}
		_, err = io.Copy(file, source)
		return errors.Join(err, file.Close())
	})
}

func (c *Client) ReadDir(ctx context.Context, name string) ([]os.FileInfo, error) {
	var entries []os.FileInfo
	err := c.WithFiles(ctx, func(files *sftp.Client) error {
		var err error
		entries, err = files.ReadDir(name)
		return err
	})
	return entries, err
}

// MkdirAll creates directories only within the gateway's granted view.
func (c *Client) MkdirAll(ctx context.Context, name string) error {
	return c.WithFiles(ctx, func(files *sftp.Client) error { return files.MkdirAll(name) })
}

// Rename uses the same SFTP rename semantics as the mount-free CLI.
func (c *Client) Rename(ctx context.Context, source, destination string) error {
	return c.WithFiles(ctx, func(files *sftp.Client) error { return files.Rename(source, destination) })
}

// PosixRename explicitly permits replacing the destination. Unlike Rename it
// works on gVisor shared mounts, which reject atomic no-replace rename.
func (c *Client) PosixRename(ctx context.Context, source, destination string) error {
	return c.WithFiles(ctx, func(files *sftp.Client) error { return files.PosixRename(source, destination) })
}

// Remove removes a file or empty directory. It never recursively deletes a tree.
func (c *Client) Remove(ctx context.Context, name string) error {
	return c.WithFiles(ctx, func(files *sftp.Client) error { return files.Remove(name) })
}

type responseBuffer struct{ bytes.Buffer }

func (b *responseBuffer) Write(p []byte) (int, error) {
	if len(p) > (16<<20)-b.Len() {
		return 0, fmt.Errorf("RPC response exceeds limit")
	}
	return b.Buffer.Write(p)
}

// CONTRACT: encoding/json.Marshal encodes each command's request type, and encoding/json.Unmarshal fills its response pointer.
func (c *Client) rpc(ctx context.Context, command string, request, response any) (dispatched bool, err error) {
	data, err := json.Marshal(request)
	if err != nil {
		return false, err
	}
	limit := protocol.MaxBoardRequestBytes
	if command == "trace" {
		limit = protocol.MaxTraceRequestBytes
	}
	if len(data) > limit {
		return false, fmt.Errorf("RPC request exceeds limit")
	}
	err = c.withSSH(ctx, func(remote *ssh.Client) error {
		session, err := remote.NewSession()
		if err != nil {
			return err
		}
		defer func() { _ = session.Close() }()
		var output responseBuffer
		session.Stdin = bytes.NewReader(data)
		session.Stdout = &output
		session.Stderr = io.Discard
		// SSH starts copying the request body only after Start succeeds.
		if err := session.Start(command); err != nil {
			return err
		}
		dispatched = true
		if err := session.Wait(); err != nil {
			return err
		}
		return json.Unmarshal(output.Bytes(), response)
	})
	return dispatched, err
}

func (c *Client) Board(ctx context.Context, request BoardRequest) (BoardResponse, error) {
	var response BoardResponse
	_, err := c.rpc(ctx, "board", request, &response)
	if err == nil && response.Error != "" {
		err = errors.New(response.Error)
	}
	return response, err
}

// Run starts a fresh remote sandbox and waits for cleanup. There is no automatic
// retry, detached job, or queue: after a transport failure side effects may have
// committed. The server must explicitly enable execution for this project.
func (c *Client) Run(ctx context.Context, request RunRequest) (RunResult, error) {
	if link, ok := ctx.Value(traceContextKey{}).(protocol.TraceLink); ok && request.Trace == nil {
		request.Trace = &link
	}
	var response RunResult
	dispatched, err := c.rpc(ctx, "run", request, &response)
	if response.Error != "" {
		if response.Code == "" {
			response.Code, response.Outcome = "remote_error", protocol.RunUnknown
		}
		return response, &RunError{Code: response.Code, Outcome: response.Outcome, Message: response.Error}
	}
	if err != nil && response.Outcome == "" {
		response.Code, response.Outcome, response.ExitCode = "transport_error", protocol.RunUnknown, -1
		if !dispatched {
			response.Code, response.Outcome = "dispatch_failed", protocol.RunNotStarted
		}
		response.Error = err.Error()
		return response, &RunError{Code: response.Code, Outcome: response.Outcome, Message: response.Error, cause: err}
	}
	if response.Outcome == "" {
		response.Outcome = protocol.RunFinished
	}
	return response, nil
}

type RunError struct {
	Code, Outcome, Message string
	cause                  error
}

func (e *RunError) Error() string { return e.Message }
func (e *RunError) Unwrap() error { return e.cause }

// Publish performs an explicit operation on versioned artifacts.
func (c *Client) Publish(ctx context.Context, request protocol.PublishRequest) (protocol.PublishResponse, error) {
	var response protocol.PublishResponse
	if err := request.Validate(); err != nil {
		return response, err
	}
	_, err := c.rpc(ctx, "publish", request, &response)
	if err == nil && response.Error != "" {
		err = &PublishError{Code: response.Error}
	}
	return response, err
}

// PublishError is a response from the gateway, including a version conflict.
type PublishError struct{ Code string }

func (e *PublishError) Error() string { return e.Code }
