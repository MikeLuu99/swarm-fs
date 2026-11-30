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

// Package protocol contains wire types shared by clients and trusted services.
// It carries no storage drivers, runtime implementation, or authentication policy.
package protocol

const MaxBoardBodyBytes = 16384
const MaxBoardRequestBytes = 128 << 10

type BoardRequest struct {
	Action      string
	Channel     string
	Description string
	Body        string
	RequestID   string
	ParentID    int64
	Thread      int64
	After       int64
	Limit       int
	WaitSeconds int `json:",omitempty"`
	RootsOnly   bool
}

type BoardChannel struct {
	Name        string
	Description string
	CreatedBy   string
	CreatedAt   string
}

type BoardMessage struct {
	ID         int64
	Channel    string
	ParentID   int64
	Author     string
	AuthorKind string
	Body       string
	RequestID  string
	CreatedAt  string
	Replies    int64
}

type BoardResponse struct {
	Channels   []BoardChannel `json:",omitempty"`
	Messages   []BoardMessage `json:",omitempty"`
	Message    *BoardMessage  `json:",omitempty"`
	Root       *BoardMessage  `json:",omitempty"`
	NextCursor int64
	Replayed   bool
	Error      string `json:",omitempty"`
}
