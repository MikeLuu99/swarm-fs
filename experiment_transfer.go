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
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/pkg/sftp"
)

const experimentManifestLimit = 1 << 20

type experimentBlob struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func experimentTransfer(ctx context.Context, action string, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("experiment "+action, flag.ContinueOnError)
	profile := f.String("profile", "", "existing pinned SSH login profile")
	timeout := f.Duration("timeout", 2*time.Minute, "operation deadline")
	var local, id string
	var version uint64
	if action == "save" {
		f.StringVar(&local, "file", "", "local checkpoint file")
		f.StringVar(&id, "request-id", "", "stable request ID for publication retries")
		f.Uint64Var(&version, "expect", ^uint64(0), "expected checkpoint pointer version")
	} else {
		f.StringVar(&local, "to", "", "local destination")
		if action == "restore" {
			f.Uint64Var(&version, "version", 0, "checkpoint version (0 restores latest)")
		}
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 2 || local == "" || *timeout <= 0 || *timeout > 24*time.Hour || !experimentPath(f.Arg(1)) ||
		len(f.Arg(1))+len("/run.json") > 4096 {
		return fmt.Errorf("invalid experiment %s arguments; run swarm-fs experiment help", action)
	}
	if action == "save" && (version == ^uint64(0) || id == "") {
		return fmt.Errorf("experiment save requires --expect and --request-id")
	}
	if *profile == "" {
		var err error
		*profile, err = mountclient.DefaultProfile()
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	remote, err := client.FromProfile(ctx, *profile, f.Arg(0))
	if err != nil {
		return err
	}
	data, err := remote.ReadFile(ctx, path.Join(f.Arg(1), "run.json"), experimentManifestLimit)
	if err != nil {
		return fmt.Errorf("read run.json: %w", err)
	}
	manifest, err := decodeRunManifest(data, f.Arg(0), f.Arg(1))
	if err != nil {
		return err
	}
	switch action {
	case "stage":
		return stageExperiment(ctx, remote, manifest, local)
	case "save":
		return saveExperiment(ctx, remote, manifest, local, version, id, stdout)
	default:
		return restoreExperiment(ctx, remote, manifest, local, version, stdout)
	}
}

func decodeRunManifest(data []byte, project, dir string) (experimentManifest, error) {
	var manifest experimentManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return experimentManifest{}, fmt.Errorf("decode run.json: %w", err)
	}
	if manifest.SchemaVersion != 1 || manifest.Project != project || manifest.RunDirectory != dir {
		return experimentManifest{}, fmt.Errorf("run manifest does not match the requested experiment")
	}
	return manifest, nil
}

func readExperimentInputs(name string) ([]experimentInput, error) {
	f, err := openRegularFile(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, experimentManifestLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > experimentManifestLimit {
		return nil, fmt.Errorf("inputs JSON exceeds %d bytes", experimentManifestLimit)
	}
	var inputs []experimentInput
	if err := json.Unmarshal(data, &inputs); err != nil {
		return nil, fmt.Errorf("decode inputs JSON: %w", err)
	}
	if len(inputs) == 0 {
		return nil, fmt.Errorf("inputs JSON requires a nonempty array")
	}
	for index := range inputs {
		inputs[index].SHA256 = strings.ToLower(inputs[index].SHA256)
		inputs[index].Verified = false
	}
	return inputs, nil
}

func (m experimentManifest) stageInputs() ([]experimentInput, error) {
	inputs := append([]experimentInput(nil), m.Inputs...)
	for _, file := range []*experimentFile{m.Dataset, m.DependencyLock} {
		if file != nil {
			inputs = append(inputs, experimentInput{Name: path.Base(file.Path), experimentFile: *file})
		}
	}
	names := make(map[string]bool, len(inputs))
	for _, input := range inputs {
		if !fs.ValidPath(input.Name) || input.Name == "." || strings.ContainsAny(input.Name, "\\\x00:") ||
			!experimentPath(input.Path) || (input.SHA256 != "" && !validArtifactDigest(input.SHA256)) {
			return nil, fmt.Errorf("invalid experiment input %q", input.Name)
		}
		name := strings.ToLower(input.Name)
		if names[name] {
			return nil, fmt.Errorf("duplicate experiment input %q", input.Name)
		}
		names[name] = true
	}
	for name := range names {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if names[parent] {
				return nil, fmt.Errorf("experiment input %q conflicts with file %q", name, parent)
			}
		}
	}
	return inputs, nil
}

func validArtifactDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && value == strings.ToLower(value)
}

func stageExperiment(ctx context.Context, remote *client.Client, manifest experimentManifest, dest string) error {
	inputs, err := manifest.stageInputs()
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if input.SHA256 == "" {
			return fmt.Errorf("experiment input %q has no checksum", input.Name)
		}
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return remote.WithFiles(ctx, func(files *sftp.Client) error {
		for _, input := range inputs {
			if err := stageRemoteArtifact(files, root, input.Name, input.Path, experimentBlob{SHA256: input.SHA256, Size: -1}); err != nil {
				return fmt.Errorf("stage %q: %w", input.Name, err)
			}
		}
		return nil
	})
}

func stageRemoteArtifact(files *sftp.Client, root *os.Root, name, source string, expected experimentBlob) (err error) {
	info, err := files.Stat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 0 || (expected.Size >= 0 && expected.Size != info.Size()) {
		return fmt.Errorf("remote artifact is not a regular file of the expected size")
	}
	f, err := files.Open(source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !opened.Mode().IsRegular() || opened.Size() != info.Size() {
		return fmt.Errorf("remote artifact changed while opening")
	}
	expected.Size = info.Size()
	return stageVerifiedArtifact(root, filepath.FromSlash(name), expected, f)
}

// stageVerifiedArtifact installs only complete files and preserves prior local files.
func stageVerifiedArtifact(root *os.Root, name string, expected experimentBlob, source io.Reader) error {
	if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	if exists, err := verifyLocalArtifact(root, name, expected); err != nil || exists {
		return err
	}
	tmp := ".swarm-fs-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	err = copyVerifiedArtifact(f, source, expected)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := root.Link(tmp, name); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		if exists, err := verifyLocalArtifact(root, name, expected); exists || err != nil {
			return err
		}
		return fmt.Errorf("destination changed while staging %q", name)
	}
	return nil
}

func verifyLocalArtifact(root *os.Root, name string, expected experimentBlob) (bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != expected.Size {
		return false, fmt.Errorf("destination %q differs from the requested artifact", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	err = errors.Join(copyVerifiedArtifact(io.Discard, f, expected), f.Close())
	return err == nil, err
}

func copyVerifiedArtifact(dst io.Writer, src io.Reader, expected experimentBlob) error {
	// Keep the source's streaming implementation, including pipelined SFTP reads.
	received, err := copyArtifact(&artifactWriter{dst: dst, remaining: expected.Size}, src)
	if err != nil {
		return err
	}
	if received != expected {
		return fmt.Errorf("artifact checksum or size mismatch")
	}
	return nil
}

type artifactWriter struct {
	dst       io.Writer
	remaining int64
}

func (w *artifactWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.remaining {
		return 0, fmt.Errorf("artifact exceeded its expected size")
	}
	n, err := w.dst.Write(data)
	w.remaining -= int64(n)
	return n, err
}

func copyArtifact(dst io.Writer, src io.Reader) (experimentBlob, error) {
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, hash), src)
	return experimentBlob{SHA256: hex.EncodeToString(hash.Sum(nil)), Size: n}, err
}
