/*
 * JuiceFS, Copyright 2026 Juicedata, Inc.
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations.
 */

package board

import (
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

func requireLocalDisk(dir string) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return err
	}
	var raw []byte
	for _, b := range stat.Fstypename {
		if b == 0 {
			break
		}
		raw = append(raw, byte(b))
	}
	kind := strings.ToLower(string(raw))
	if strings.Contains(kind, "fuse") || strings.Contains(kind, "fskit") || kind == "nfs" || kind == "smbfs" {
		return fmt.Errorf("live board SQLite must use local disk, not FUSE, NFS, or SMB storage")
	}
	return nil
}
