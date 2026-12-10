/*
 * Swarm-FS, Copyright 2026, The Swarm-FS Authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     https://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/pkg/sftp"
)

type runDiffKey struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

type runDiffValue struct {
	Value    string `json:"value,omitempty"`
	Path     string `json:"path,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Verified bool   `json:"verified,omitempty"`
}

type runDiffChange struct {
	runDiffKey
	Status string        `json:"status"`
	Before *runDiffValue `json:"before,omitempty"`
	After  *runDiffValue `json:"after,omitempty"`
}

func diffCommand(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("diff", flag.ContinueOnError)
	profile := f.String("profile", "", "existing pinned SSH login profile")
	timeout := f.Duration("timeout", 2*time.Minute, "operation deadline")
	nameStatus := f.Bool("name-status", false, "show statuses and names only")
	jsonOut := f.Bool("json", false, "write an array of changes as JSON")
	const usage = "usage: swarm-fs diff [--name-status | --json] PROJECT FROM_RUN TO_RUN [-- INPUT_PATH...]"
	f.Usage = func() {
		_, _ = fmt.Fprintln(f.Output(), usage)
		f.PrintDefaults()
	}
	var filters []string
	if i := slices.Index(args, "--"); i >= 0 {
		filters = slices.Clone(args[i+1:])
		args = args[:i]
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	positionals := f.Args()
	if len(positionals) > 3 {
		if err := f.Parse(positionals[3:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if f.NArg() == 0 {
			positionals = positionals[:3]
		}
	}
	if len(positionals) != 3 || *timeout <= 0 || *timeout > 24*time.Hour || (*nameStatus && *jsonOut) {
		return errors.New(usage)
	}
	project, from, to := positionals[0], positionals[1], positionals[2]
	for _, dir := range []string{from, to} {
		if !experimentPath(dir) || len(dir)+len("/run.json") > 4096 {
			return fmt.Errorf("run directories must be clean absolute paths below the project root")
		}
	}
	for i, filter := range filters {
		filter = strings.TrimSuffix(filter, "/")
		if !fs.ValidPath(filter) || filter == "." || strings.ContainsAny(filter, "\\\x00:") {
			return fmt.Errorf("input filters must be clean relative paths")
		}
		filters[i] = filter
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
	remote, err := client.FromProfile(ctx, *profile, project)
	if err != nil {
		return err
	}
	changes, err := diffRuns(ctx, remote, project, from, to, filters)
	if err != nil {
		return err
	}
	if *jsonOut {
		return json.NewEncoder(stdout).Encode(changes)
	}
	for _, change := range changes {
		name := change.Kind
		if change.Name != "" {
			name += " " + strconv.Quote(change.Name)
		}
		if *nameStatus {
			_, err = fmt.Fprintf(stdout, "%s\t%s\n", change.Status, name)
		} else {
			_, err = fmt.Fprintf(stdout, "%s\t%s\t%s -> %s\n",
				change.Status, name, change.Before.summary(), change.After.summary())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func diffRuns(ctx context.Context, remote *client.Client, project, from, to string, filters []string) ([]runDiffChange, error) {
	var changes []runDiffChange
	err := remote.WithFiles(ctx, func(files *sftp.Client) error {
		before, err := readDiffManifest(files, project, from)
		if err != nil {
			return fmt.Errorf("read first run manifest: %w", err)
		}
		after, err := readDiffManifest(files, project, to)
		if err != nil {
			return fmt.Errorf("read second run manifest: %w", err)
		}
		changes = compareRunEntries(before, after, filters)
		checked := make(map[string]bool)
		for _, change := range changes {
			for _, value := range []*runDiffValue{change.Before, change.After} {
				if value == nil || value.Path == "" || checked[value.Path] {
					continue
				}
				info, err := files.Stat(value.Path)
				if err != nil || !info.Mode().IsRegular() {
					return fmt.Errorf("a changed input source is unavailable in the current filesystem view")
				}
				checked[value.Path] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

func readDiffManifest(files *sftp.Client, project, dir string) (map[runDiffKey]runDiffValue, error) {
	file, err := files.Open(path.Join(dir, "run.json"))
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, experimentManifestLimit+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return nil, err
	}
	if len(data) > experimentManifestLimit {
		return nil, fmt.Errorf("run manifest exceeds %d bytes", experimentManifestLimit)
	}
	manifest, err := decodeRunManifest(data, project, dir)
	if err != nil {
		return nil, err
	}
	return runEntries(manifest)
}

func runEntries(manifest experimentManifest) (map[runDiffKey]runDiffValue, error) {
	// Legacy dataset and lock fields have independent identities, even if their basenames match.
	entries := make(map[runDiffKey]runDiffValue, len(manifest.Inputs)+5)
	named := experimentManifest{Inputs: manifest.Inputs}
	inputs, err := named.stageInputs()
	if err != nil {
		return nil, err
	}
	for _, input := range inputs {
		if input.SHA256 == "" {
			return nil, fmt.Errorf("named input is missing its digest")
		}
		entries[runDiffKey{Kind: "input", Name: input.Name}] = inputDiffValue(input.experimentFile)
	}
	for kind, file := range map[string]*experimentFile{"dataset": manifest.Dataset, "dependency_lock": manifest.DependencyLock} {
		if file != nil {
			if !experimentPath(file.Path) || !validArtifactDigest(file.SHA256) {
				return nil, fmt.Errorf("invalid legacy input in run manifest")
			}
			entries[runDiffKey{Kind: kind}] = inputDiffValue(*file)
		}
	}
	if manifest.CodeRevision != "" {
		entries[runDiffKey{Kind: "code_revision"}] = runDiffValue{Value: manifest.CodeRevision}
	}
	if manifest.Seed != nil {
		entries[runDiffKey{Kind: "seed"}] = runDiffValue{Value: strconv.FormatInt(*manifest.Seed, 10)}
	}
	if manifest.Checkpoint != "" {
		relative, ok := strings.CutPrefix(manifest.Checkpoint, manifest.RunDirectory+"/")
		if !ok || !experimentPath("/"+relative) {
			return nil, fmt.Errorf("invalid checkpoint path in run manifest")
		}
		entries[runDiffKey{Kind: "checkpoint"}] = runDiffValue{Value: relative}
	}
	return entries, nil
}

func inputDiffValue(file experimentFile) runDiffValue {
	return runDiffValue{Path: file.Path, SHA256: file.SHA256, Verified: file.Verified}
}

func compareRunEntries(before, after map[runDiffKey]runDiffValue, filters []string) []runDiffChange {
	keys := make(map[runDiffKey]struct{}, len(before)+len(after))
	for key := range maps.Keys(before) {
		keys[key] = struct{}{}
	}
	for key := range maps.Keys(after) {
		keys[key] = struct{}{}
	}
	sorted := slices.SortedFunc(maps.Keys(keys), func(a, b runDiffKey) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	changes := make([]runDiffChange, 0)
	for _, key := range sorted {
		a, existed := before[key]
		b, exists := after[key]
		if (existed && exists && a == b) || !matchesDiffFilter(filters, key.Name, a.Path, b.Path) {
			continue
		}
		change := runDiffChange{runDiffKey: key, Status: "M"}
		if existed {
			change.Before = &a
		} else {
			change.Status = "A"
		}
		if exists {
			change.After = &b
		} else {
			change.Status = "D"
		}
		changes = append(changes, change)
	}
	return changes
}

func matchesDiffFilter(filters []string, name, before, after string) bool {
	if len(filters) == 0 {
		return true
	}
	names := []string{name}
	if name == "" && (before != "" || after != "") {
		names = []string{path.Base(before), path.Base(after)}
	}
	for _, filter := range filters {
		for _, candidate := range names {
			if candidate == filter || strings.HasPrefix(candidate, filter+"/") {
				return true
			}
		}
	}
	return false
}

func (v *runDiffValue) summary() string {
	if v == nil {
		return "-"
	}
	if v.Path != "" {
		return fmt.Sprintf("%q sha256=%s verified=%t", v.Path, v.SHA256, v.Verified)
	}
	return strconv.Quote(v.Value)
}
