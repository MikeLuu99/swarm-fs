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

package mountclient

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/gateway"
)

type accessWatch struct {
	revision string
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
}

func (w *accessWatch) close() {
	w.cancel()
	<-w.done
}

// This separate, pinned SSH connection detects revocation even when FSKit
// satisfies filesystem operations entirely from its local caches.
func watchAccess(ctx context.Context, config, login string) (*accessWatch, error) {
	watchCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(watchCtx, "ssh", "-F", config, "-l", login, "anton-fs", "watch-access")
	cmd.Stderr = io.Discard // Retry failures are reported once by the mount owner.
	cmd.WaitDelay = 3 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	w := &accessWatch{ctx: watchCtx, cancel: cancel, done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		defer close(w.done)
		defer cancel()
		reader := bufio.NewReaderSize(stdout, 512)
		line, err := reader.ReadSlice('\n')
		var view gateway.AccessView
		if err == nil {
			err = json.Unmarshal(line, &view)
		}
		if err == nil {
			_, decodeErr := hex.DecodeString(view.Revision)
			if view.Version != 1 || len(view.Revision) != 64 || strings.ToLower(view.Revision) != view.Revision || decodeErr != nil {
				err = fmt.Errorf("unsupported access-watch response")
			}
		}
		if err == nil {
			w.revision = view.Revision
		}
		ready <- err
		if err == nil {
			// Only the first bounded status frame is allowed. EOF or an
			// unexpected byte invalidates the view and closes the watcher.
			_, _ = reader.ReadByte()
		}
		cancel()
		_ = cmd.Wait()
	}()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-ready:
		if err != nil {
			w.close()
			return nil, fmt.Errorf("gateway access watch unavailable: %w", err)
		}
		return w, nil
	case <-ctx.Done():
		w.close()
		return nil, ctx.Err()
	case <-timer.C:
		w.close()
		return nil, fmt.Errorf("gateway access watch timed out")
	}
}
