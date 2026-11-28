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

	"golang.org/x/sys/unix"
)

func requireLocalDisk(dir string) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return err
	}
	switch uint64(stat.Type) {
	case 0x65735546, 0x6969, 0xff534d42, 0x517b:
		return fmt.Errorf("live board SQLite must use local disk, not FUSE, NFS, or SMB storage")
	}
	return nil
}
