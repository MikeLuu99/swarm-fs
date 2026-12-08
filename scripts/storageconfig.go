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

// Package scripts embeds the storage URL checks for standalone CLI builds.
package scripts

import (
	"context"
	_ "embed"
	"fmt"
	"os/exec"
	"strings"
)

//go:embed storage-urls.sh
var storageURLs string

// ValidateURLs uses the same allowlist as the hosted mount and Fly packager.
// Values travel through the environment, and the script emits fixed errors.
func ValidateURLs(ctx context.Context, meta, endpoint string) error {
	run := exec.CommandContext(ctx, "bash", "-c", storageURLs+"\nvalidate_storage_urls")
	run.Env = []string{"META_URL=" + meta, "R2_ENDPOINT=" + endpoint}
	output, err := run.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if message := strings.TrimSpace(string(output)); message != "" {
		return fmt.Errorf("%s", message)
	}
	return fmt.Errorf("cannot validate storage URLs: %w", err)
}
