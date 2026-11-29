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
	"strings"
)

func lowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, c := range value {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func (fs *filesystem) local(name string) (string, error) {
	name, err := local(name)
	if err != nil || fs.revision == "" {
		return name, err
	}
	alias, rest, nested := strings.Cut(name, "/")
	prefix := "v-" + fs.revision + "-"
	if !strings.HasPrefix(alias, prefix) || !lowerHex(strings.TrimPrefix(alias, prefix), 32) {
		return "", os.ErrNotExist
	}
	if !nested {
		return ".", nil
	}
	return rest, nil
}
