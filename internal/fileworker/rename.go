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

package fileworker

import (
	"os"
	"path"
)

// SFTP v3 Rename must not replace a destination created by another writer.
// Open parent directories through os.Root, then perform an atomic no-replace
// rename relative to those descriptors; a separate existence check is unsafe.
func renameNoReplace(root *os.Root, oldname, newname string) error {
	olddir, err := root.Open(path.Dir(oldname))
	if err != nil {
		return err
	}
	defer func() { _ = olddir.Close() }()
	newdir, err := root.Open(path.Dir(newname))
	if err != nil {
		return err
	}
	defer func() { _ = newdir.Close() }()
	return renameAtNoReplace(int(olddir.Fd()), path.Base(oldname), int(newdir.Fd()), path.Base(newname))
}
