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

// anton-fs provides a trusted task launcher and authenticated filesystem mounts.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Set by scripts/package-release.sh. Source builds remain identifiable as dev.
var releaseVersion = "dev"

func executableDir() (string, error) {
	name, err := os.Executable()
	if err != nil {
		return "", err
	}
	name, err = filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	return filepath.Dir(name), nil
}

func dashboardAssets() string {
	if dir, err := executableDir(); err == nil {
		assets := filepath.Join(dir, "dashboard", "dist")
		if info, err := os.Stat(filepath.Join(assets, "index.html")); err == nil && info.Mode().IsRegular() {
			return assets
		}
	}
	return "dashboard/dist"
}

func updateCommand(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	check := flags.Bool("check", false, "show installed and latest published versions without updating")
	version := flags.String("version", "", "install or select this release tag")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || (*check && *version != "") {
		return fmt.Errorf("usage: swarm-fs update [--check | --version TAG]")
	}
	dir, err := executableDir()
	if err != nil {
		return err
	}
	releases := filepath.Dir(dir)
	installer := filepath.Join(dir, "install.sh")
	info, err := os.Lstat(installer)
	if releaseVersion == "dev" || filepath.Base(dir) != releaseVersion || filepath.Base(releases) != "releases" ||
		err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("update requires a release installed by install.sh; reinstall or update through your current package manager")
	}
	binDir := os.Getenv("SWARM_FS_BIN_DIR")
	if binDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		binDir = filepath.Join(home, ".local", "bin")
	}
	selected, err := filepath.EvalSymlinks(filepath.Join(binDir, "swarm-fs"))
	if err != nil || selected != filepath.Join(dir, "swarm-fs") {
		return fmt.Errorf("update must run from the active install.sh installation; set SWARM_FS_BIN_DIR if you used a custom bin directory")
	}

	// Reuse the installer shipped in the current bundle. The downloaded update
	// is data until it passes the installer's checksum and package checks.
	c := exec.CommandContext(ctx, "/bin/sh", append([]string{installer}, args...)...)
	c.Env = append(os.Environ(), "SWARM_FS_INSTALL_DIR="+filepath.Dir(releases))
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = 5 * time.Second
	if err := c.Run(); err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	return nil
}
