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

// Package boardconfig contains trusted board settings without a storage driver.
package boardconfig

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/MikeLuu99/swarm-fs/internal/identity"
)

type Config struct{ Directory, Namespace string }

func (c Config) Validate() error {
	if !filepath.IsAbs(c.Directory) || filepath.Clean(c.Directory) != c.Directory || c.Directory == "/" || !identity.Name.MatchString(c.Namespace) {
		return fmt.Errorf("board needs a clean absolute local directory and a filesystem namespace")
	}
	return nil
}

// ValidateRoots keeps the live database and trusted IPC outside granted trees.
func ValidateRoots(cfg Config, socket string, roots []string) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		for _, private := range []string{cfg.Directory, socket} {
			if root == private || strings.HasPrefix(private, strings.TrimSuffix(root, "/")+"/") || strings.HasPrefix(root, strings.TrimSuffix(private, "/")+"/") {
				return fmt.Errorf("board storage and socket must be separate from project data, runs, state, and runtimes")
			}
		}
	}
	return nil
}
