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

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/crypto/ssh"
)

// This is an authenticated transport adapter. Storage and messaging access
// policy are owned by the independent board service.
func (s Server) board(ctx context.Context, a access, key ssh.PublicKey, ch ssh.Channel) {
	var response protocol.BoardResponse
	var exitErr error
	defer func() {
		if exitErr != nil {
			sendExit(ch, exitErr)
			return
		}
		err := json.NewEncoder(ch).Encode(response)
		sendExit(ch, err)
	}()
	bodyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	stop := context.AfterFunc(bodyCtx, func() { _ = ch.Close() })
	var request protocol.BoardRequest
	err := protocol.Decode(ch, &request, protocol.MaxBoardRequestBytes)
	stopped := stop()
	cancel()
	if err != nil || !stopped {
		response.Error = "invalid bounded board request"
		return
	}
	if _, err := s.sessionIdentity(a, key); err != nil || ctx.Err() != nil {
		exitErr = os.ErrPermission
		return
	}
	socket, err := boardrpc.SocketForConfig(s.ConfigFile)
	if err != nil {
		response.Error = "board service configuration is unavailable"
		return
	}
	callCtx, cancelCall := context.WithTimeout(ctx, 35*time.Second)
	defer cancelCall()
	response, err = boardrpc.Call(callCtx, socket, boardrpc.Envelope{
		Principal: boardrpc.Principal{User: a.user, Project: a.project, PublicKey: string(ssh.MarshalAuthorizedKey(key))}, Request: request,
	})
	if err != nil {
		response.Error = err.Error()
	}
}
