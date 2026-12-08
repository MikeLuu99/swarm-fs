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

package sandbox

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
)

// RunnerConfig selects one trusted backend. An omitted Type retains the legacy
// Bubblewrap configuration format; newly generated configurations use gvisor.
// A backend failure never selects another backend.
type RunnerConfig struct {
	Type         string `json:",omitempty"`
	Executable   string
	CgroupParent string
}

func (r RunnerConfig) Validate() error {
	if r.Type != "" && r.Type != "bubblewrap" && r.Type != "gvisor" {
		return fmt.Errorf("unsupported sandbox runner %q", r.Type)
	}
	if !filepath.IsAbs(r.Executable) || !filepath.IsAbs(r.CgroupParent) {
		return fmt.Errorf("sandbox executable and cgroup parent must be absolute trusted paths")
	}
	return nil
}

func (r RunnerConfig) Run(ctx context.Context, s Spec, stdout, stderr io.Writer) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if r.Type == "gvisor" {
		return (GVisorRunner{Executable: r.Executable, CgroupParent: r.CgroupParent}).Run(ctx, s, stdout, stderr)
	}
	return (BubblewrapRunner{Executable: r.Executable, CgroupParent: r.CgroupParent}).Run(ctx, s, stdout, stderr)
}

// RunWorker starts a filesystem worker whose input and output are the caller's
// protocol streams. A worker keeps the task grants, identity, and limits but
// has no private /work and /output run directories.
func (r RunnerConfig) RunWorker(ctx context.Context, s Spec, in io.Reader, out, stderr io.Writer) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if r.Type == "gvisor" {
		return (GVisorRunner{Executable: r.Executable, CgroupParent: r.CgroupParent}).RunWorker(ctx, s, in, out, stderr)
	}
	return (BubblewrapRunner{Executable: r.Executable, CgroupParent: r.CgroupParent}).RunWorker(ctx, s, in, out, stderr)
}

// GVisorRunner uses runsc's OCI interface with the systrap platform. Limits
// include the runtime, filesystem proxy and task; all enter one cgroup before
// execution. It requires a privileged Linux worker and never falls back.
type GVisorRunner struct {
	Executable   string
	CgroupParent string
}
