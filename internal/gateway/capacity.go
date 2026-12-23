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

package gateway

import "sync"

// executionSlots counts running executions against the global cap and, when
// positive, a per-project cap. Both are checked under one lock, so a request
// never takes global capacity while it waits for project capacity.
type executionSlots struct {
	sync.Mutex
	active   int
	projects map[string]int
}

func (s *executionSlots) acquire(project string, global, perProject int) bool {
	s.Lock()
	defer s.Unlock()
	if s.active >= global || perProject > 0 && s.projects[project] >= perProject {
		return false
	}
	s.active++
	if s.projects == nil {
		s.projects = make(map[string]int)
	}
	s.projects[project]++
	return true
}

func (s *executionSlots) release(project string) {
	s.Lock()
	defer s.Unlock()
	s.active--
	s.projects[project]--
	if s.projects[project] == 0 {
		delete(s.projects, project)
	}
}

// identitySlots counts authenticated connections per identity. A zero maximum
// admits every identity and leaves only the gateway-wide connection cap.
type identitySlots struct {
	sync.Mutex
	active map[string]int
}

func (s *identitySlots) acquire(identity string, maximum int) bool {
	s.Lock()
	defer s.Unlock()
	if maximum > 0 && s.active[identity] >= maximum {
		return false
	}
	if s.active == nil {
		s.active = make(map[string]int)
	}
	s.active[identity]++
	return true
}

func (s *identitySlots) release(identity string) {
	s.Lock()
	defer s.Unlock()
	if s.active[identity]--; s.active[identity] <= 0 {
		delete(s.active, identity)
	}
}
