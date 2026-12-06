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
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

const MaxPublishBytes = 64 << 10

var publishID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

type PublishRequest struct {
	Action   string  `json:"action"`
	Path     string  `json:"path"`
	Expected *uint64 `json:"expected,omitempty"`
	Version  uint64  `json:"version,omitempty"`
	After    uint64  `json:"after,omitempty"`
	ID       string  `json:"request_id,omitempty"`
	Run      string  `json:"run_id,omitempty"`
	Data     []byte  `json:"data,omitempty"`
}

type PublishEvent struct {
	Project string `json:"project"`
	Path    string `json:"path"`
	Version uint64 `json:"version"`
	Before  uint64 `json:"before"`
	Actor   string `json:"actor"`
	ID      string `json:"request_id"`
	Run     string `json:"run_id,omitempty"`
	SHA256  string `json:"sha256"`
	Time    string `json:"time"`
}

type PublishResponse struct {
	Event   *PublishEvent  `json:"event,omitempty"`
	History []PublishEvent `json:"history,omitempty"`
	Data    []byte         `json:"data,omitempty"`
	Current *uint64        `json:"current,omitempty"`
	Error   string         `json:"error,omitempty"`
}

func (r PublishRequest) Validate() error {
	if len(r.Path) > 1024 || r.Path == "/" || !strings.HasPrefix(r.Path, "/") ||
		strings.ContainsAny(r.Path, "\\\x00") || !fs.ValidPath(r.Path[1:]) {
		return fmt.Errorf("publish requires a canonical absolute project file path")
	}
	switch r.Action {
	case "put":
		if r.Expected != nil && *r.Expected < ^uint64(0) && r.Version == 0 && r.After == 0 &&
			publishID.MatchString(r.ID) && (r.Run == "" || publishID.MatchString(r.Run)) && len(r.Data) <= MaxPublishBytes {
			return nil
		}
	case "get", "history":
		if r.Expected == nil && r.ID == "" && r.Run == "" && len(r.Data) == 0 &&
			((r.Action == "get" && r.After == 0) || (r.Action == "history" && r.Version == 0)) {
			return nil
		}
	}
	return fmt.Errorf("invalid publish operation or arguments")
}
