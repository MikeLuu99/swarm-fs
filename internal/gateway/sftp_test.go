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
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSFTPInputRechecksBetweenBufferedPackets(t *testing.T) {
	first := []byte{0, 0, 0, 3, 1, 2, 3}
	second := []byte{0, 0, 0, 2, 4, 5}
	source := bytes.NewReader(bytes.Join([][]byte{first, second}, nil))
	checks := 0
	rejected := false
	input := &sftpInput{
		source: source,
		check: func() error {
			checks++
			if checks == 1 && source.Len() == len(second) {
				return nil
			}
			return os.ErrPermission
		},
		reject: func() { rejected = true },
	}
	// Force delivery in multiple calls. The previous decision only covers the
	// first packet, even though both packets are already buffered in source.
	got := make([]byte, len(first))
	if _, err := io.ReadFull(input, got[:2]); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(input, got[2:]); err != nil || !bytes.Equal(got, first) || checks != 1 {
		t.Fatalf("first packet: %v, checks=%d, err=%v", got, checks, err)
	}
	for i := 0; i < 2; i++ {
		n, err := input.Read(got)
		if n != 0 || !errors.Is(err, os.ErrPermission) || !rejected || checks != 2 {
			t.Fatalf("rejected packet returned bytes or reused admission: %d %v %v %d", n, err, rejected, checks)
		}
	}
}

func TestSFTPInputRejectsInvalidFrames(t *testing.T) {
	for name, frame := range map[string][]byte{
		"partial header": {0, 0, 0},
		"partial body":   {0, 0, 0, 2, 1},
		"missing body":   {0, 0, 0, 1},
		"empty body":     {0, 0, 0, 0},
		"oversize":       {0, 4, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			rejected := false
			input := &sftpInput{
				source: bytes.NewReader(frame),
				check:  func() error { t.Error("partial or invalid frame reached policy check"); return nil },
				reject: func() { rejected = true },
			}
			if n, err := input.Read(make([]byte, 16)); n != 0 || err == nil || !rejected {
				t.Fatalf("invalid frame: n=%d err=%v reject=%t", n, err, rejected)
			}
		})
	}
}

func TestSFTPInputFailsClosedOnEmptyPolicy(t *testing.T) {
	file := filepath.Join(t.TempDir(), "gateway.json")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s := Server{ConfigFile: file}
	check := s.sftpPolicyCheck(t.Context(), access{}, nil)
	if err := check(); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("empty policy must be denied: %v", err)
	}
}
