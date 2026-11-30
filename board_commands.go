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

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"github.com/MikeLuu99/swarm-fs/internal/boardservice"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
)

func boardCommand(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, _ = fmt.Fprintln(os.Stdout, `Project-scoped message boards (same SSH login as filesystem mounts):
  swarm-fs board channels [--profile FILE] PROJECT
  swarm-fs board create-channel --channel NAME [--description TEXT] PROJECT
  swarm-fs board read [--channel general] [--after CURSOR] [--thread ID] [--limit 50] PROJECT
  swarm-fs board post [--channel general] [--reply-to ID] [--request-id ID] --body TEXT PROJECT
  swarm-fs board post [--channel general] [--request-id ID] --body-file FILE PROJECT
  swarm-fs board wait [--after CURSOR] [--wait 25] PROJECT

Operator service:
  swarm-fs board serve --config gateway.json [--socket /private/path/board.sock]

Client subcommands accept --profile FILE. Responses are JSON. Put flags before
PROJECT. Reuse a request ID to safely retry an uncertain post. --body-file -
reads stdin. Board authors and project access come from SSH authentication.
The board uses separate local SQLite storage, not JuiceFS metadata.`)
		return nil
	}
	if args[0] == "serve" {
		f := flag.NewFlagSet("board serve", flag.ContinueOnError)
		config := f.String("config", "", "trusted board/shared identity configuration")
		socket := f.String("socket", "", "private Unix socket; defaults to BoardServiceSocket")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *config == "" || f.NArg() != 0 {
			return fmt.Errorf("usage: swarm-fs board serve --config FILE [--socket PATH]")
		}
		if *socket == "" {
			value, err := boardrpc.SocketForConfig(*config)
			if err != nil {
				return err
			}
			*socket = value
		}
		return boardservice.Serve(ctx, *config, *socket)
	}
	action := args[0]
	if action != "channels" && action != "create-channel" && action != "read" && action != "post" && action != "wait" {
		return fmt.Errorf("unknown board command; run swarm-fs board help")
	}
	defaultProfile, err := mountclient.DefaultProfile()
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("board "+action, flag.ContinueOnError)
	profile := f.String("profile", defaultProfile, "existing pinned SSH profile")
	request := board.Request{Action: action}
	f.StringVar(&request.Channel, "channel", "general", "project channel")
	var body, bodyFile string
	switch action {
	case "create-channel":
		f.StringVar(&request.Description, "description", "", "channel description")
	case "read", "wait":
		request.Action = "messages"
		if action == "wait" {
			request.Action = "wait"
			f.IntVar(&request.WaitSeconds, "wait", 25, "maximum wait in seconds (1..25)")
		}
		f.Int64Var(&request.After, "after", 0, "resume after this message ID")
		f.Int64Var(&request.Thread, "thread", 0, "read a root message and its replies")
		f.IntVar(&request.Limit, "limit", 50, "maximum messages (1..100)")
	case "post":
		f.StringVar(&body, "body", "", "message body")
		f.StringVar(&bodyFile, "body-file", "", "body file, or - for stdin")
		f.StringVar(&request.RequestID, "request-id", "", "stable retry ID; generated if omitted")
		f.Int64Var(&request.ParentID, "reply-to", 0, "top-level message ID to reply to")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("select one PROJECT after flags; run swarm-fs board help")
	}
	if action == "post" {
		if (body == "") == (bodyFile == "") {
			return fmt.Errorf("choose exactly one of --body or --body-file")
		}
		if bodyFile != "" {
			var input io.Reader = os.Stdin
			if bodyFile != "-" {
				file, err := os.Open(bodyFile)
				if err != nil {
					return err
				}
				defer func() { _ = file.Close() }()
				input = file
			}
			data, err := io.ReadAll(io.LimitReader(input, board.MaxBodyBytes+1))
			if err != nil {
				return err
			}
			body = string(data)
		}
		if len(body) > board.MaxBodyBytes {
			return fmt.Errorf("message exceeds 16384 bytes")
		}
		request.Body = body
		if request.RequestID == "" {
			request.RequestID = rand.Text()
		}
		fmt.Fprintln(os.Stderr, "request ID:", request.RequestID)
	}
	p, err := mountclient.Load(*profile)
	if err != nil {
		return fmt.Errorf("load SSH profile (login first): %w", err)
	}
	duration := 20 * time.Second
	if action == "wait" {
		if request.WaitSeconds < 1 || request.WaitSeconds > 25 {
			return fmt.Errorf("wait must be 1..25 seconds")
		}
		duration = time.Duration(request.WaitSeconds+10) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	response, err := mountclient.Board(ctx, p, f.Arg(0), request, os.Stderr)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(response)
}

// boardWorker is a controller-only Docker exec entry point. SSH clients can
// invoke only the bounded "board" RPC, which never reaches this command.
func boardWorker(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("board-worker", flag.ContinueOnError)
	config := f.String("config", "/run/anton-fs/gateway.json", "trusted gateway configuration")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected board worker arguments")
	}
	var input board.AdminRequest
	if err := board.Decode(os.Stdin, &input); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	response, err := boardrpc.Admin(ctx, *config, input)
	if err != nil {
		response.Error = err.Error()
	}
	return json.NewEncoder(os.Stdout).Encode(response)
}
