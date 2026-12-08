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

package protocol

import (
	"encoding/base64"
	"unicode/utf8"
)

// FileContent carries file bytes in a JSON-safe form.
type FileContent struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
	Bytes    int    `json:"bytes"`
}

func EncodeFile(name string, data []byte) FileContent {
	if utf8.Valid(data) {
		return FileContent{Path: name, Content: string(data), Encoding: "utf8", Bytes: len(data)}
	}
	return FileContent{Path: name, Content: base64.StdEncoding.EncodeToString(data), Encoding: "base64", Bytes: len(data)}
}
