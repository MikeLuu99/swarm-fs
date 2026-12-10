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

package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"
)

func FuzzVerifiedExperimentTransfer(f *testing.F) {
	f.Add([]byte("checkpoint data"), []byte("checkpoint data"), false)
	f.Add([]byte("checkpoint data"), []byte("checkpoint datA"), false)
	f.Add([]byte("checkpoint data"), []byte("checkpoint"), false)
	f.Add([]byte("checkpoint data"), []byte("checkpoint data"), true)
	f.Add([]byte{}, []byte{0}, false)
	f.Fuzz(func(t *testing.T, target, received []byte, interrupted bool) {
		if len(target)+len(received) > 128<<10 {
			t.Skip("bounded transfer fixture")
		}
		dest := t.TempDir()
		root, err := os.OpenRoot(dest)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		expected := experimentBlob{SHA256: fmt.Sprintf("%x", sha256.Sum256(target)), Size: int64(len(target))}
		name := filepath.Join("nested", "checkpoint")
		var source io.Reader = bytes.NewReader(received)
		if interrupted {
			source = io.MultiReader(source, iotest.ErrReader(io.ErrUnexpectedEOF))
		}
		err = stageVerifiedArtifact(root, name, expected, source)
		visible, readErr := root.ReadFile(name)
		if bytes.Equal(target, received) && !interrupted {
			if err != nil || readErr != nil || !bytes.Equal(visible, target) {
				t.Fatalf("valid file did not commit: %v %v", err, readErr)
			}
		} else if err == nil || !os.IsNotExist(readErr) {
			t.Fatalf("invalid file became visible: %v %v", err, readErr)
		}
		if err := stageVerifiedArtifact(root, name, expected, bytes.NewReader(target)); err != nil {
			t.Fatalf("valid retry failed: %v", err)
		}
		different := append(bytes.Clone(target), 0xff)
		conflict := experimentBlob{SHA256: fmt.Sprintf("%x", sha256.Sum256(different)), Size: int64(len(different))}
		if err := stageVerifiedArtifact(root, name, conflict, bytes.NewReader(different)); err == nil {
			t.Fatal("a different artifact replaced an existing file")
		}
		visible, err = root.ReadFile(name)
		if err != nil || !bytes.Equal(visible, target) {
			t.Fatalf("retry or conflict changed the installed artifact: %v", err)
		}
		entries, err := os.ReadDir(dest)
		if err != nil || len(entries) != 1 || entries[0].Name() != "nested" {
			t.Fatalf("staging files leaked: %v %v", entries, err)
		}
	})
}

func TestExperimentStagingRejectsOverlappingAndEscapingDestinations(t *testing.T) {
	for _, pair := range [][2]string{
		{"../escape", "legal"}, {"duplicate", "Duplicate"}, {"issue", "issue/child"},
		{"a", "A/sub"}, {"absolute", "/escape"},
	} {
		manifest := experimentManifest{Inputs: []experimentInput{
			{Name: pair[0], experimentFile: experimentFile{Path: "/data/a"}},
			{Name: pair[1], experimentFile: experimentFile{Path: "/data/b"}},
		}}
		if _, err := manifest.stageInputs(); err == nil {
			t.Fatalf("accepted unsafe input destinations %q", pair)
		}
	}
	dest, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dest, "symlink")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	blob := []byte("a complete artifact")
	expected := experimentBlob{SHA256: fmt.Sprintf("%x", sha256.Sum256(blob)), Size: int64(len(blob))}
	if err := stageVerifiedArtifact(root, "symlink/file", expected, bytes.NewReader(blob)); err == nil {
		t.Fatal("staging followed a symlink outside the destination root")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("staging changed the directory outside the destination root: %v %v", entries, err)
	}
}
