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
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorageSetup(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("storage helper requires bash")
	}
	for _, tc := range []struct {
		name, action, change, help string
		wantFailure                bool
	}{
		{name: "check", action: "check"},
		{name: "cache overrides", action: "mount", change: "JUICEFS_CACHE_SIZE_MB=32\nJUICEFS_BUFFER_SIZE_MB=16\nJUICEFS_MAX_READAHEAD_MB=0\nJUICEFS_PREFETCH=0\nJUICEFS_CACHE_FREE_SPACE_RATIO=0.25"},
		{name: "cache can be disabled", action: "mount", change: "JUICEFS_CACHE_SIZE_MB=0"},
		{name: "negative cache size", action: "mount", change: "JUICEFS_CACHE_SIZE_MB=-1", wantFailure: true},
		{name: "noninteger buffer", action: "mount", change: "JUICEFS_BUFFER_SIZE_MB=3.5", wantFailure: true},
		{name: "zero buffer", action: "mount", change: "JUICEFS_BUFFER_SIZE_MB=0", wantFailure: true},
		{name: "unbounded prefetch", action: "mount", change: "JUICEFS_PREFETCH=65", wantFailure: true},
		{name: "excessive readahead", action: "mount", change: "JUICEFS_MAX_READAHEAD_MB=65", wantFailure: true},
		{name: "invalid free space ratio", action: "mount", change: "JUICEFS_CACHE_FREE_SPACE_RATIO=1.0", wantFailure: true},
		{name: "zero free space", action: "mount", change: "JUICEFS_CACHE_FREE_SPACE_RATIO=0.0", wantFailure: true},
		{name: "bad cache value redacted", action: "mount", change: "JUICEFS_CACHE_SIZE_MB='private-invalid-value'", wantFailure: true},
		{name: "root cache", action: "mount", change: "JUICEFS_CACHE_DIR=/", wantFailure: true},
		{name: "cache parent of mount", action: "mount", change: "JUICEFS_CACHE_DIR=$(dirname \"$JUICEFS_MOUNTPOINT\")", wantFailure: true},
		{name: "unclean cache", action: "mount", change: "JUICEFS_CACHE_DIR=/tmp/../srv/juicefs/cache", wantFailure: true},
		{name: "format is explicit", action: "format-new"},
		{name: "mount existing volume", action: "mount"},
		{name: "missing R2 credentials", action: "format-new", change: "unset SECRET_KEY", wantFailure: true},
		{name: "mount uses stored R2 credentials", action: "mount", change: "unset ACCESS_KEY SECRET_KEY JUICEFS_VOLUME"},
		{name: "missing volume name on format", action: "format-new", change: "unset JUICEFS_VOLUME", wantFailure: true},
		{name: "legacy password file ignored", action: "mount", change: "META_PASSWORD_FILE=/missing-password-file"},
		{name: "unsupported isolation", action: "mount", help: "--hide-internal", wantFailure: true},
		{name: "wrong metadata engine", action: "mount", change: "META_URL=sqlite3:///tmp/test.db", wantFailure: true},
		{name: "nonnumeric PostgreSQL port", action: "mount", change: "META_URL=postgres://user@db:private-invalid-value/juicefs", wantFailure: true},
		{name: "empty PostgreSQL port", action: "check", change: "META_URL=postgres://user@db:/juicefs", wantFailure: true},
		{name: "zero PostgreSQL port", action: "check", change: "META_URL=postgres://user@db:0/juicefs", wantFailure: true},
		{name: "out of range PostgreSQL port", action: "check", change: "META_URL=postgres://user@db:65536/juicefs", wantFailure: true},
		{name: "PostgreSQL custom port", action: "check", change: "META_URL=postgres://user@db:65535/juicefs"},
		{name: "PostgreSQL IPv6 default port", action: "check", change: "META_URL='postgres://user@[::1]/juicefs'"},
		{name: "PostgreSQL IPv6 explicit port", action: "check", change: "META_URL='postgres://user@[2001:db8::1]:5432/juicefs?sslmode=require'"},
		{name: "PostgreSQL IPv6 invalid port", action: "check", change: "META_URL='postgres://user@[::1]:bogus/juicefs'", wantFailure: true},
		{name: "password in arguments", action: "mount", change: "META_URL=postgres://user:secret@db/juicefs", wantFailure: true},
		{name: "query password", action: "mount", change: "META_URL='postgres://user@db/juicefs?password=private-invalid-value'", wantFailure: true},
		{name: "encoded query password", action: "mount", change: "META_URL='postgres://user@db/juicefs?%70assword=private-invalid-value'", wantFailure: true},
		{name: "query after sslmode", action: "mount", change: "META_URL='postgres://user@db/juicefs?sslmode=require&password=private-invalid-value'", wantFailure: true},
		{name: "R2 credentials", action: "format-new", change: fmt.Sprintf("R2_ENDPOINT=https://%s@account.r2.cloudflarestorage.com", url.UserPassword("object-access-key", "object-secret-key")), wantFailure: true},
		{name: "R2 path", action: "format-new", change: "R2_ENDPOINT=https://account.r2.cloudflarestorage.com/private-invalid-value", wantFailure: true},
		{name: "R2 query", action: "format-new", change: "R2_ENDPOINT='https://account.r2.cloudflarestorage.com?token=private-invalid-value'", wantFailure: true},
		{name: "multiple safe query options", action: "check", change: "META_URL='postgres://user@db/juicefs?sslmode=require&channel_binding=require&connect_timeout=10'"},
		{name: "cache exposed", action: "mount", change: "JUICEFS_CACHE_DIR=$JUICEFS_MOUNTPOINT/cache", wantFailure: true},
		{name: "insecure R2 endpoint", action: "format-new", change: "R2_ENDPOINT=http://account.r2.cloudflarestorage.com", wantFailure: true},
		{name: "missing password on check", action: "check", change: "unset META_PASSWORD", wantFailure: true},
		{name: "missing password on format", action: "format-new", change: "unset META_PASSWORD", wantFailure: true},
		{name: "missing password on mount", action: "mount", change: "unset META_PASSWORD", wantFailure: true},
		{name: "empty password", action: "mount", change: "META_PASSWORD=''", wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, data string, mode os.FileMode) string {
				t.Helper()
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, []byte(data), mode); err != nil {
					t.Fatal(err)
				}
				return p
			}
			calls := filepath.Join(dir, "calls")
			help := tc.help
			if help == "" {
				help = "--no-internal"
			}
			mock := write("juicefs", `#!/usr/bin/env bash
if [[ $1 == mount && $2 == --help ]]; then
    echo "$MOCK_HELP"
    exit 0
fi
printf '%s\0' "$@" > "$MOCK_CALLS"
test "${META_PASSWORD:-}" = "$MOCK_PASSWORD" || exit 1
if [[ $1 == mount ]]; then
    [[ -z ${ACCESS_KEY:-}${SECRET_KEY:-}${JUICEFS_VOLUME:-} ]]
else
    [[ -n ${ACCESS_KEY:-} && -n ${SECRET_KEY:-} ]]
fi
`, 0700)
			password := `database-secret $special! "quoted" \value`
			// Paths are generated by testing and contain no single quotes.
			config := "JUICEFS_BIN='" + mock + "'\n" +
				"META_URL='postgres://juicefs@localhost/juicefs?sslmode=disable'\n" +
				"META_PASSWORD='" + password + "'\n" +
				"R2_ENDPOINT=https://account.r2.cloudflarestorage.com\nR2_BUCKET=agent-data\n" +
				"ACCESS_KEY=object-access-key\nSECRET_KEY=object-secret-key\nJUICEFS_VOLUME=agents\n" +
				"JUICEFS_MOUNTPOINT='" + filepath.Join(dir, "mount") + "'\n" +
				"JUICEFS_CACHE_DIR='" + filepath.Join(dir, "cache") + "'\n" + tc.change + "\n"
			envfile := write("storage.env", config, 0600)
			cmd := exec.Command("bash", "scripts/storage.sh", tc.action, envfile)
			cmd.Env = append(os.Environ(), "MOCK_HELP="+help, "MOCK_CALLS="+calls, "MOCK_PASSWORD="+password)
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.wantFailure {
				t.Fatalf("error=%v output=%s", err, out)
			}
			data, readErr := os.ReadFile(calls)
			for _, secret := range []string{password, "object-access-key", "object-secret-key", "private-invalid-value"} {
				if strings.Contains(string(data), secret) || strings.Contains(string(out), secret) {
					t.Fatal("credential appeared in arguments or helper output")
				}
			}
			if tc.wantFailure || tc.action == "check" {
				if !os.IsNotExist(readErr) {
					t.Fatalf("check or rejected setup executed a mutation: %q %v", data, readErr)
				}
				return
			}
			if readErr != nil {
				t.Fatal(readErr)
			}
			args := string(data)
			if tc.action == "format-new" {
				if !strings.HasPrefix(args, "format\x00--no-update\x00--storage\x00s3\x00--bucket\x00https://account.r2.cloudflarestorage.com/agent-data\x00") {
					t.Fatalf("wrong format arguments: %q", args)
				}
			} else {
				if !strings.HasPrefix(args, "mount\x00--no-internal\x00--backup-meta\x000\x00--cache-dir\x00") {
					t.Fatalf("wrong mount arguments: %q", args)
				}
				for _, flag := range []string{"--writeback=false\x00", "--open-cache=0\x00"} {
					if !strings.Contains(args, flag) {
						t.Fatal("unsafe cache write/metadata policy")
					}
				}
				expected := map[string]string{"--cache-size": "1024M", "--free-space-ratio": "0.2", "--buffer-size": "64M", "--max-readahead": "8M", "--prefetch": "1"}
				if tc.name == "cache overrides" {
					expected = map[string]string{"--cache-size": "32M", "--free-space-ratio": "0.25", "--buffer-size": "16M", "--max-readahead": "0M", "--prefetch": "0"}
				}
				if tc.name == "cache can be disabled" {
					expected["--cache-size"] = "0M"
				}
				for flag, value := range expected {
					if !strings.Contains(args, flag+"\x00"+value+"\x00") {
						t.Fatalf("missing budget %s=%s", flag, value)
					}
				}
			}
		})
	}
}

func TestVerifyMountedStorage(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("mounted storage check requires jq")
	}
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("juicefs", "#!/bin/sh\nprintf '%s\\n' --no-internal\n", 0700)
	write("mountpoint", "#!/bin/sh\nexit 0\n", 0700)
	write("timeout", "#!/bin/sh\nshift\nexec \"$@\"\n", 0700)
	write("storage.env", fmt.Sprintf(`JUICEFS_BIN='%s/juicefs'
META_URL='postgres://user@db.example.test/volume?sslmode=verify-full'
META_PASSWORD='fixture-only-secret'
R2_ENDPOINT='https://test.r2.cloudflarestorage.com'
R2_BUCKET='expected'
JUICEFS_MOUNTPOINT='%s/mounted'
JUICEFS_CACHE_DIR='%s/cache'
`, dir, dir, dir), 0600)
	if err := os.Mkdir(filepath.Join(dir, "mounted"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, fixture := range []struct {
		name, raw string
		valid     bool
	}{
		{"match", `{"NoInternal":true,"Format":{"Storage":"s3","Bucket":"https://test.r2.cloudflarestorage.com/expected/"}}`, true},
		{"wrong bucket", `{"NoInternal":true,"Format":{"Storage":"s3","Bucket":"https://test.r2.cloudflarestorage.com/different","SecretKey":"fixture-only-secret"}}`, false},
		{"unsafe controls", `{"NoInternal":false,"Format":{"Storage":"s3","Bucket":"https://test.r2.cloudflarestorage.com/expected"}}`, false},
		{"malformed config", `fixture-only-secret`, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			write("mounted/.config", fixture.raw, 0600)
			out, err := exec.Command("bash", "scripts/storage.sh", "verify-mount", filepath.Join(dir, "storage.env")).CombinedOutput()
			if (err == nil) != fixture.valid || strings.Contains(string(out), "fixture-only-secret") {
				t.Fatalf("unexpected verification status or output: %v", err)
			}
		})
	}
}
