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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/pkg/sftp"
)

const checkpointDirectory = ".checkpoints"

func (m experimentManifest) checkpointRequest(action string) (protocol.PublishRequest, error) {
	prefix := m.RunDirectory + "/"
	relative, valid := strings.CutPrefix(m.Checkpoint, prefix)
	first, _, _ := strings.Cut(relative, "/")
	if !valid || !experimentPath(m.Checkpoint) || first == "run.json" ||
		first == ".run.json.tmp" || first == checkpointDirectory {
		return protocol.PublishRequest{}, fmt.Errorf("run requires a supported --checkpoint path")
	}
	return protocol.PublishRequest{Action: action, Path: m.Checkpoint}, nil
}

func saveExperiment(ctx context.Context, remote *client.Client, manifest experimentManifest, name string, version uint64, id string, stdout io.Writer) error {
	req, err := manifest.checkpointRequest("put")
	if err != nil {
		return err
	}
	req.Expected, req.ID = &version, id
	if err := req.Validate(); err != nil {
		return err
	}
	f, err := openRegularFile(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = f.Close() })
	defer stop()
	expected, err := copyArtifact(io.Discard, f)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dir := path.Join(manifest.RunDirectory, checkpointDirectory)
	if err := remote.WithFiles(ctx, func(files *sftp.Client) error {
		return storeExperimentCheckpoint(files, dir, expected, f)
	}); err != nil {
		return fmt.Errorf("stage checkpoint: %w", err)
	}
	req.Data, err = json.Marshal(expected)
	if err != nil {
		return err
	}
	return publishExperimentPointer(ctx, remote, req, stdout)
}

func storeExperimentCheckpoint(files *sftp.Client, dir string, expected experimentBlob, src io.Reader) error {
	if err := files.MkdirAll(dir); err != nil {
		return err
	}
	final := path.Join(dir, expected.SHA256)
	if err := verifyRemoteArtifact(files, final, expected); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp := path.Join(dir, ".upload-"+rand.Text())
	f, err := files.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	defer func() { _ = files.Remove(tmp) }()
	if err := errors.Join(copyVerifiedArtifact(f, src, expected), f.Close()); err != nil {
		return err
	}
	if err := verifyRemoteArtifact(files, tmp, expected); err != nil {
		return err
	}
	if err := files.Link(tmp, final); err != nil {
		// An identical concurrent save can have installed the blob first.
		if verifyErr := verifyRemoteArtifact(files, final, expected); verifyErr != nil {
			return errors.Join(err, verifyErr)
		}
	}
	return nil
}

func verifyRemoteArtifact(files *sftp.Client, name string, expected experimentBlob) error {
	info, err := files.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != expected.Size {
		return fmt.Errorf("stored artifact differs from its expected file type or size")
	}
	f, err := files.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(copyVerifiedArtifact(io.Discard, f, expected), f.Close())
}

func publishExperimentPointer(ctx context.Context, remote *client.Client, req protocol.PublishRequest, stdout io.Writer) error {
	result, err := remote.Publish(ctx, req)
	if err != nil && result.Error == "" {
		return err
	}
	return errors.Join(err, json.NewEncoder(stdout).Encode(result))
}

func restoreExperiment(ctx context.Context, remote *client.Client, manifest experimentManifest, dest string, version uint64, stdout io.Writer) error {
	req, err := manifest.checkpointRequest("get")
	if err != nil {
		return err
	}
	req.Version = version
	result, err := remote.Publish(ctx, req)
	if err != nil {
		return err
	}
	var expected experimentBlob
	if err := json.Unmarshal(result.Data, &expected); err != nil {
		return fmt.Errorf("decode checkpoint pointer: %w", err)
	}
	if result.Event == nil || !validArtifactDigest(expected.SHA256) || expected.Size < 0 {
		return fmt.Errorf("invalid checkpoint pointer")
	}
	root, err := os.OpenRoot(filepath.Dir(dest))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	err = remote.WithFiles(ctx, func(files *sftp.Client) error {
		name := path.Join(manifest.RunDirectory, checkpointDirectory, expected.SHA256)
		return stageRemoteArtifact(files, root, filepath.Base(dest), name, expected)
	})
	if err != nil {
		return fmt.Errorf("restore checkpoint: %w", err)
	}
	return json.NewEncoder(stdout).Encode(result.Event)
}
