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

package mcpserver

import (
	"context"
	"errors"
	"io"
	"log"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Serve runs a single stdio session. Closing input or cancelling ctx cancels
// active remote calls before the SDK waits for its handlers to finish.
func Serve(ctx context.Context, backend Backend, options Options, input io.ReadCloser, output io.WriteCloser) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(context.Canceled)
	if options.TraceRun != "" && options.Trace != nil {
		// EOF cancels tools immediately. Give any completed calls a bounded
		// chance to reach the local spool before the adapter exits.
		traceCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
		defer stop()
		options.observer = traceObserver(traceCtx, options)
		defer func() {
			drain, cancel := context.WithTimeout(traceCtx, 2*time.Second)
			defer cancel()
			if err := options.observer.Wait(drain); err != nil {
				log.Printf("telemetry observations still pending at shutdown: %v", err)
			}
		}()
	}
	server, err := New(ctx, backend, options)
	if err != nil {
		return err
	}
	err = server.Run(ctx, &mcp.IOTransport{Reader: &sessionInput{ReadCloser: input, cancel: cancel}, Writer: output, MaxLineLength: 4 << 20})
	if errors.Is(context.Cause(ctx), io.EOF) {
		return nil
	}
	return err
}

type sessionInput struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

func (r *sessionInput) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil {
		r.cancel(err)
	}
	return n, err
}
func (r *sessionInput) Close() error { r.cancel(context.Canceled); return r.ReadCloser.Close() }
