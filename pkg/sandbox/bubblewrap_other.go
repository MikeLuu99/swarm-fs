//go:build !linux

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

package sandbox

import (
	"context"
	"fmt"
	"io"
)

func (BubblewrapRunner) Run(context.Context, Spec, io.Writer, io.Writer) error {
	return fmt.Errorf("Bubblewrap requires Linux with delegated cgroup v2")
}

func (BubblewrapRunner) RunWithInput(context.Context, Spec, io.Reader, io.Writer, io.Writer) error {
	return fmt.Errorf("Bubblewrap requires Linux with delegated cgroup v2")
}
