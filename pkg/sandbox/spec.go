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

// Package sandbox constructs agent filesystem views over an existing JuiceFS
// mount. Policies and specifications belong to the trusted controller, not tasks.
package sandbox

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

type Mount struct {
	Source   string
	Target   string
	Writable bool
}

type Identity struct {
	UID uint32
	GID uint32
}

type Limits struct {
	MemoryBytes int64
	PIDs        int64
	// CPUQuota is microseconds of CPU time per 100000 microsecond period.
	CPUQuota int64
}

type NetworkPolicy string

const NetworkDisabled NetworkPolicy = "disabled"

// Spec is runtime-independent. Only disabled networking is supported initially.
// RuntimeRoot is an administrator-built, credential-free root filesystem.
type Spec struct {
	RuntimeRoot string
	Mounts      []Mount
	Identity    Identity
	Command     []string
	Network     NetworkPolicy
	Limits      Limits
}

type Runner interface {
	Run(context.Context, Spec, io.Writer, io.Writer) error
}

// BubblewrapRunner requires a delegated cgroup v2 parent with cpu, memory and
// pids enabled. It never falls back to unconfined execution.
type BubblewrapRunner struct {
	Executable   string
	CgroupParent string
}

// Grant paths are relative to Policy.Root. Targets are under /memory, /inputs
// or /project. /memory and /inputs grants must be read-only.
type Grant struct {
	Path     string
	Target   string
	Writable bool
}

// Policy is trusted configuration. Agents select neither roles nor host paths.
// Root, RunsRoot, RuntimeRoot and all source ancestors must be controlled by
// the controller; tasks may modify only the contents of writable grants.
type Policy struct {
	Root        string
	RunsRoot    string
	StateRoot   string `json:",omitempty"`
	RuntimeRoot string
	Roles       map[string][]Grant
	Agents      map[string][]string
	Identity    Identity
	Limits      Limits
}

// Prepare authorizes an agent and allocates a fresh workspace and output. The
// caller owns retention of the returned run directory, including on Run failure.
func (p Policy) Prepare(agent string, command []string) (Spec, string, error) {
	s, err := p.PrepareWorker(agent, command)
	if err != nil {
		return Spec{}, "", err
	}
	run, err := os.MkdirTemp(p.RunsRoot, "run-")
	if err != nil {
		return Spec{}, "", err
	}
	for _, target := range []string{"/work", "/output"} {
		source := filepath.Join(run, target[1:])
		if err := os.Mkdir(source, 0700); err != nil {
			return Spec{}, run, err
		}
		s.Mounts = append(s.Mounts, Mount{Source: source, Target: target, Writable: true})
	}
	return s, run, nil
}

// PrepareWorker authorizes a filesystem worker that serves caller-owned
// streams. The worker receives the agent's grants, private state, identity and
// limits, but no run directory: /work and /output stay empty and read-only.
func (p Policy) PrepareWorker(agent string, command []string) (Spec, error) {
	s := Spec{RuntimeRoot: p.RuntimeRoot, Identity: p.Identity, Limits: p.Limits,
		Command: append([]string(nil), command...), Network: NetworkDisabled}
	var err error
	s.Mounts, err = p.resolveGrants(agent)
	if err != nil {
		return Spec{}, err
	}
	// Validate grants before touching persistent state.
	if err := s.validate(false); err != nil {
		return Spec{}, err
	}
	if p.StateRoot != "" {
		state := filepath.Join(p.StateRoot, agent)
		if err := os.Mkdir(state, 0700); err != nil && !os.IsExist(err) {
			return Spec{}, err
		}
		if err := realDirectory(state); err != nil {
			return Spec{}, err
		}
		if err := privateStateDirectory(state); err != nil {
			return Spec{}, err
		}
		s.Mounts = append(s.Mounts, Mount{Source: state, Target: "/project/state", Writable: true})
		if err := s.validate(false); err != nil {
			return Spec{}, err
		}
	}
	return s, nil
}

// ResolveProjectFile maps a canonical logical file path to its project-relative
// source. It uses the same grant resolution as Prepare without allocating a run.
func (p Policy) ResolveProjectFile(agent, target string, write bool) (string, bool) {
	mounts, err := p.resolveGrants(agent)
	if err != nil {
		return "", false
	}
	s := Spec{RuntimeRoot: p.RuntimeRoot, Mounts: mounts}
	if s.validateMounts(false) != nil {
		return "", false
	}
	for _, mount := range mounts {
		name, inside := strings.CutPrefix(target, mount.Target+"/")
		if inside && (!write || mount.Writable) {
			source, err := filepath.Rel(p.Root, mount.Source)
			if err != nil {
				return "", false
			}
			return "/" + filepath.ToSlash(filepath.Join(source, name)), true
		}
	}
	return "", false
}

func (p Policy) resolveGrants(agent string) ([]Mount, error) {
	roles, ok := p.Agents[agent]
	if !ok || len(roles) == 0 {
		return nil, fmt.Errorf("agent %q has no assigned roles", agent)
	}
	for _, dir := range []string{p.Root, p.RunsRoot, p.RuntimeRoot} {
		if err := realDirectory(dir); err != nil {
			return nil, err
		}
	}
	if err := p.validateRootLayout(); err != nil {
		return nil, err
	}
	if p.StateRoot != "" {
		if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`).MatchString(agent) {
			return nil, fmt.Errorf("invalid stateful agent identity")
		}
		if err := realDirectory(p.StateRoot); err != nil {
			return nil, err
		}
		if err := realDirectory(filepath.Join(p.RuntimeRoot, "project/state")); err != nil {
			return nil, err
		}
	}
	return p.grantMounts(roles)
}

// ValidateLayout checks roots, resource limits, and role combinations without
// accessing worker directories. Prepare and the runner check them on disk.
func (p Policy) ValidateLayout() error {
	for _, dir := range []string{p.Root, p.RunsRoot, p.RuntimeRoot} {
		if err := validateDirectoryPath(dir); err != nil {
			return err
		}
	}
	if p.StateRoot != "" {
		if err := validateDirectoryPath(p.StateRoot); err != nil {
			return err
		}
	}
	if err := p.validateRootLayout(); err != nil {
		return err
	}
	if err := p.Limits.validate(); err != nil {
		return err
	}
	validateRoles := func(roles []string) error {
		mounts, err := p.grantMounts(roles)
		if err != nil {
			return err
		}
		return (Spec{RuntimeRoot: p.RuntimeRoot, Mounts: mounts}).validateMountLayout(false)
	}
	for role := range p.Roles {
		if err := validateRoles([]string{role}); err != nil {
			return fmt.Errorf("role %q: %w", role, err)
		}
	}
	for agent, roles := range p.Agents {
		if err := validateRoles(roles); err != nil {
			return fmt.Errorf("identity %q: %w", agent, err)
		}
	}
	return nil
}

func (p Policy) validateRootLayout() error {
	if overlaps(p.Root, p.RuntimeRoot) || overlaps(p.RunsRoot, p.RuntimeRoot) {
		return fmt.Errorf("runtime must be separate from data and run directories")
	}
	if p.StateRoot != "" {
		for _, root := range []string{p.Root, p.RunsRoot, p.RuntimeRoot} {
			if overlaps(root, p.StateRoot) {
				return fmt.Errorf("private agent state must be separate from data, runs and runtime")
			}
		}
	}
	return nil
}

func (p Policy) grantMounts(roles []string) ([]Mount, error) {
	var mounts []Mount
	for _, role := range roles {
		grants, exists := p.Roles[role]
		if !exists {
			return nil, fmt.Errorf("unknown role %q", role)
		}
		for _, g := range grants {
			if g.Path == "." || filepath.IsAbs(g.Path) || filepath.Clean(g.Path) != g.Path || g.Path == ".." || strings.HasPrefix(g.Path, ".."+string(filepath.Separator)) || strings.ContainsRune(g.Path, 0) {
				return nil, fmt.Errorf("invalid grant path %q", g.Path)
			}
			source := filepath.Join(p.Root, g.Path)
			if overlaps(source, p.RunsRoot) {
				return nil, fmt.Errorf("grant %q overlaps private run storage", g.Path)
			}
			if !grantTarget(g.Target) || (g.Writable && !within("/project", g.Target)) {
				return nil, fmt.Errorf("invalid grant target or access: %q", g.Target)
			}
			if p.StateRoot != "" && overlaps(g.Target, "/project/state") {
				return nil, fmt.Errorf("grant overlaps private agent state target")
			}
			mount := Mount{Source: source, Target: g.Target, Writable: g.Writable}
			duplicate := false
			for _, prior := range mounts {
				if prior == mount {
					duplicate = true
				}
			}
			if !duplicate {
				mounts = append(mounts, mount)
			}
		}
	}
	return mounts, nil
}

func (s Spec) validate(requireRun bool) error {
	if err := realDirectory(s.RuntimeRoot); err != nil {
		return fmt.Errorf("runtime: %w", err)
	}
	if s.RuntimeRoot == "/" {
		return fmt.Errorf("host root cannot be the runtime")
	}
	if s.Network != NetworkDisabled {
		return fmt.Errorf("unsupported network policy %q", s.Network)
	}
	if err := s.Limits.validate(); err != nil {
		return err
	}
	if len(s.Command) == 0 || !path.IsAbs(s.Command[0]) {
		return fmt.Errorf("command must have an absolute executable path inside the sandbox")
	}
	for _, arg := range s.Command {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("command contains NUL")
		}
	}
	return s.validateMounts(requireRun)
}

func (limits Limits) validate() error {
	if limits.MemoryBytes <= 0 || limits.PIDs <= 0 || limits.CPUQuota < 1000 {
		return fmt.Errorf("positive memory, PID and CPU limits (quota >= 1000) are required")
	}
	return nil
}

func (s Spec) validateMounts(requireRun bool) error {
	if err := s.validateMountLayout(requireRun); err != nil {
		return err
	}
	for _, m := range s.Mounts {
		if err := realDirectory(m.Source); err != nil {
			return err
		}
		if err := realDirectory(filepath.Join(s.RuntimeRoot, m.Target)); err != nil {
			return fmt.Errorf("runtime must contain real mount targets: %w", err)
		}
	}
	// These are replaced by private filesystems; runtime symlinks are forbidden.
	for _, target := range []string{"/proc", "/dev", "/tmp", "/work", "/output"} {
		if err := realDirectory(filepath.Join(s.RuntimeRoot, target)); err != nil {
			return err
		}
	}
	return nil
}

func (s Spec) validateMountLayout(requireRun bool) error {
	work, output := false, false
	for i, m := range s.Mounts {
		if path.Clean(m.Target) != m.Target || (!grantTarget(m.Target) && m.Target != "/work" && m.Target != "/output") {
			return fmt.Errorf("invalid mount target %q", m.Target)
		}
		if m.Writable && (within("/memory", m.Target) || within("/inputs", m.Target)) {
			return fmt.Errorf("%s must be read-only", m.Target)
		}
		if overlaps(s.RuntimeRoot, m.Source) {
			return fmt.Errorf("mount source overlaps runtime: %s", m.Source)
		}
		for _, prior := range s.Mounts[:i] {
			if overlaps(prior.Target, m.Target) || overlaps(prior.Source, m.Source) {
				return fmt.Errorf("overlapping mount sources or targets: %s and %s", prior.Target, m.Target)
			}
		}
		work = work || (m.Target == "/work" && m.Writable)
		output = output || (m.Target == "/output" && m.Writable)
	}
	if requireRun && (!work || !output) {
		return fmt.Errorf("private writable /work and /output mounts are required")
	}
	return nil
}

func grantTarget(target string) bool {
	return !strings.ContainsAny(target, "\x00\n") && path.Clean(target) == target && (within("/memory", target) || within("/inputs", target) || within("/project", target))
}

func within(parent, child string) bool {
	if parent == "/" {
		return path.IsAbs(child)
	}
	return child == parent || strings.HasPrefix(child, parent+"/")
}

func overlaps(a, b string) bool { return within(a, b) || within(b, a) }

func validateDirectoryPath(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsRune(dir, 0) {
		return fmt.Errorf("directory must be absolute and clean: %q", dir)
	}
	return nil
}

func realDirectory(dir string) error {
	if err := validateDirectoryPath(dir); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if real != dir {
		return fmt.Errorf("directory must not contain symlinks: %s", dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", dir)
	}
	return nil
}
