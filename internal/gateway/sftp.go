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
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"golang.org/x/crypto/ssh"
)

// Match the worker's pkg/sftp packet size limit, excluding the length field.
const maxSFTPPacket = 256 * 1024

// sftpInput forwards only complete frames admitted by the trusted gateway.
// The worker still parses SFTP and enforces path and mount permissions.
type sftpInput struct {
	source io.Reader
	check  func() error
	reject context.CancelFunc
	frame  []byte
	offset int
	err    error
}

func (r *sftpInput) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.err != nil {
		return 0, r.err
	}
	if r.offset == len(r.frame) {
		if err := r.nextFrame(); err != nil {
			r.err = err
			if err != io.EOF {
				r.reject()
			}
			return 0, err
		}
	}
	n := copy(p, r.frame[r.offset:])
	r.offset += n
	return n, nil
}

func (r *sftpInput) nextFrame() error {
	var header [4]byte
	if _, err := io.ReadFull(r.source, header[:]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length == 0 || length > maxSFTPPacket {
		return fmt.Errorf("invalid SFTP packet length: %d", length)
	}
	size := len(header) + int(length)
	if cap(r.frame) < size {
		r.frame = make([]byte, size)
	} else {
		r.frame = r.frame[:size]
	}
	copy(r.frame, header[:])
	if _, err := io.ReadFull(r.source, r.frame[len(header):]); err != nil {
		return fmt.Errorf("read SFTP packet body: %w", err)
	}
	// Read the policy after receiving the whole request. Bytes from an old
	// authorization snapshot must never authorize a partial or later frame.
	if err := r.check(); err != nil {
		return err
	}
	r.offset = 0
	return nil
}

// Read each request's policy snapshot. Reuse validation only for identical
// bytes, so atomic replacements and same-size policy changes are observed.
func (s Server) sftpPolicyCheck(ctx context.Context, admitted access, key ssh.PublicKey) func() error {
	var validated []byte
	return func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := os.ReadFile(s.ConfigFile)
		if err != nil {
			return os.ErrPermission
		}
		if validated == nil || !bytes.Equal(data, validated) {
			cfg, err := s.decodeConfig(data)
			if err != nil {
				return os.ErrPermission
			}
			if err := cfg.checkRevision(admitted, key); err != nil {
				return err
			}
			validated = data
		}
		return ctx.Err()
	}
}
