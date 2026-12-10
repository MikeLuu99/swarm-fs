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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/pkg/sftp"
)

type experimentFile struct {
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Verified bool   `json:"verified"`
}

type experimentInput struct {
	Name string `json:"name"`
	experimentFile
}

type experimentManifest struct {
	SchemaVersion  int               `json:"schema_version"`
	Project        string            `json:"project"`
	RunDirectory   string            `json:"run_directory"`
	CreatedAt      time.Time         `json:"created_at"`
	CodeRevision   string            `json:"code_revision,omitempty"`
	Dataset        *experimentFile   `json:"dataset,omitempty"`
	DependencyLock *experimentFile   `json:"dependency_lock,omitempty"`
	Inputs         []experimentInput `json:"inputs,omitempty"`
	Seed           *int64            `json:"seed,omitempty"`
	Checkpoint     string            `json:"checkpoint,omitempty"`
}

func experimentCommand(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(stdout, `Record a run, stage verified inputs, or hand off a checkpoint.
  swarm-fs experiment init [--profile FILE] [--timeout 2m] [--code-revision REV]
    [--dataset PATH [--dataset-sha256 HEX]] [--lock PATH] [--seed N]
    [--inputs LOCAL_JSON] [--checkpoint RELATIVE_PATH] PROJECT RUN_DIRECTORY
  swarm-fs experiment stage --to LOCAL_DIRECTORY [--profile FILE] PROJECT RUN_DIRECTORY
  swarm-fs experiment save --file LOCAL_FILE --expect VERSION --request-id ID
    [--profile FILE] PROJECT RUN_DIRECTORY
  swarm-fs experiment restore --to LOCAL_FILE [--version VERSION] [--profile FILE]
    PROJECT RUN_DIRECTORY

Run, dataset, and lock paths are absolute paths in the SFTP view.
The init run directory must be new and its parent must exist. Flags precede PROJECT.
The inputs JSON lists named files with optional precomputed SHA-256 digests.
Each operation accepts --timeout (default 2m). Save and restore require publish support.`)
		return err
	}
	switch args[0] {
	case "init":
		return experimentInit(ctx, args[1:], stdout)
	case "stage", "save", "restore":
		return experimentTransfer(ctx, args[0], args[1:], stdout)
	default:
		return fmt.Errorf("unknown experiment command %q; run swarm-fs experiment help", args[0])
	}
}

func experimentInit(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("experiment init", flag.ContinueOnError)
	profile := f.String("profile", "", "existing pinned SSH login profile")
	timeout := f.Duration("timeout", 2*time.Minute, "maximum time for file operations and checksums")
	revision := f.String("code-revision", "", "code version or commit to record")
	dataset := f.String("dataset", "", "dataset file in the SFTP view")
	datasetHash := f.String("dataset-sha256", "", "precomputed SHA-256 to record without downloading the dataset")
	lock := f.String("lock", "", "dependency lock file in the SFTP view")
	inputs := f.String("inputs", "", "local JSON array of named experiment inputs")
	seed := f.Int64("seed", 0, "seed supplied to the training code")
	checkpoint := f.String("checkpoint", "", "optional relative checkpoint path within the run directory")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 2 || *timeout <= 0 || *timeout > 24*time.Hour {
		return fmt.Errorf("provide PROJECT and RUN_DIRECTORY and a positive timeout of at most 24h")
	}
	runDir := f.Arg(1)
	if !experimentPath(runDir) || len(runDir)+len("/.run.json.tmp") > 4096 {
		return fmt.Errorf("run directory must be a clean absolute path below the project root")
	}
	if len(*revision) > 256 || !utf8.ValidString(*revision) || strings.ContainsRune(*revision, 0) {
		return fmt.Errorf("code revision must be valid text up to 256 bytes")
	}
	manifest := experimentManifest{
		SchemaVersion: 1,
		Project:       f.Arg(0),
		RunDirectory:  runDir,
		CreatedAt:     time.Now().UTC(),
		CodeRevision:  *revision,
	}
	f.Visit(func(option *flag.Flag) {
		if option.Name == "seed" {
			manifest.Seed = seed
		}
	})
	if *checkpoint != "" {
		first, _, _ := strings.Cut(*checkpoint, "/")
		if !experimentPath("/"+*checkpoint) || len(runDir)+1+len(*checkpoint) > 4096 ||
			first == "run.json" || first == ".run.json.tmp" {
			return fmt.Errorf("checkpoint must be a clean relative path within the run directory")
		}
		manifest.Checkpoint = path.Join(runDir, *checkpoint)
	}
	if *dataset != "" {
		if !experimentPath(*dataset) {
			return fmt.Errorf("dataset must be a clean absolute path in the SFTP view")
		}
		manifest.Dataset = &experimentFile{Path: *dataset}
	}
	if *datasetHash != "" {
		if manifest.Dataset == nil {
			return fmt.Errorf("--dataset-sha256 requires --dataset")
		}
		decoded, err := hex.DecodeString(*datasetHash)
		if err != nil || len(decoded) != sha256.Size {
			return fmt.Errorf("dataset SHA-256 must contain 64 hexadecimal digits")
		}
		manifest.Dataset.SHA256 = hex.EncodeToString(decoded)
	}
	if *lock != "" {
		if !experimentPath(*lock) {
			return fmt.Errorf("lock must be a clean absolute path in the SFTP view")
		}
		manifest.DependencyLock = &experimentFile{Path: *lock}
	}
	if *inputs != "" {
		var err error
		manifest.Inputs, err = readExperimentInputs(*inputs)
		if err != nil {
			return err
		}
		if _, err := manifest.stageInputs(); err != nil {
			return err
		}
	}
	var err error
	if *profile == "" {
		*profile, err = mountclient.DefaultProfile()
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	remote, err := client.FromProfile(ctx, *profile, manifest.Project)
	if err != nil {
		return err
	}
	data, err := initializeExperiment(ctx, remote, manifest)
	if err != nil {
		return err
	}
	_, err = stdout.Write(data)
	return err
}

func experimentPath(name string) bool {
	return len(name) <= 4096 && name != "/" && utf8.ValidString(name) && !strings.ContainsAny(name, "\\\x00") &&
		path.IsAbs(name) && path.Clean(name) == name
}

func initializeExperiment(ctx context.Context, remote *client.Client, manifest experimentManifest) ([]byte, error) {
	var data []byte
	err := remote.WithFiles(ctx, func(files *sftp.Client) error {
		if _, hasLink := files.HasExtension("hardlink@openssh.com"); !hasLink {
			return fmt.Errorf("gateway must support atomic hard links to create run.json")
		}
		inputs := []*experimentFile{manifest.Dataset, manifest.DependencyLock}
		for index := range manifest.Inputs {
			inputs = append(inputs, &manifest.Inputs[index].experimentFile)
		}
		for _, input := range inputs {
			if input != nil {
				if err := checksumExperimentFile(files, input); err != nil {
					return fmt.Errorf("read experiment input %q: %w", input.Path, err)
				}
			}
		}
		var err error
		data, err = json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if len(data) > experimentManifestLimit {
			return fmt.Errorf("experiment manifest exceeds %d bytes", experimentManifestLimit)
		}
		if err := files.Mkdir(manifest.RunDirectory); err != nil {
			return fmt.Errorf("create new run directory %q (its parent must exist and be writable): %w", manifest.RunDirectory, err)
		}
		file := path.Join(manifest.RunDirectory, "run.json")
		tmp := path.Join(manifest.RunDirectory, ".run.json.tmp")
		handle, err := files.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err == nil {
			n, writeErr := handle.Write(data)
			if n != len(data) && writeErr == nil {
				writeErr = io.ErrShortWrite
			}
			err = errors.Join(writeErr, handle.Close())
			if err == nil {
				err = files.Link(tmp, file)
			}
			// The ordinary cleanup never touches an existing run.json.
			_ = files.Remove(tmp)
		}
		if err != nil {
			return fmt.Errorf("publish experiment manifest %q; check this path before retrying: %w", file, err)
		}
		return nil
	})
	return data, err
}

func checksumExperimentFile(files *sftp.Client, input *experimentFile) (err error) {
	stat, err := files.Stat(input.Path)
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file")
	}
	file, err := files.Open(input.Path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	before, err := file.Stat()
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file")
	}
	if input.SHA256 != "" {
		return nil // The caller supplied the digest. Open still checks read access.
	}
	digest := sha256.New()
	read, err := io.Copy(digest, file)
	if err != nil {
		return err
	}
	after, err := file.Stat()
	if err != nil {
		return err
	}
	if before.Size() != read || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return fmt.Errorf("file changed while calculating its checksum")
	}
	input.SHA256 = hex.EncodeToString(digest.Sum(nil))
	input.Verified = true
	return nil
}
