#!/usr/bin/env python3
"""Bounded demo client: authenticated SFTP files and the project's message board.

Uses a controller-prepared private lab directory. It never reads cloud secrets or
chooses roles. This is a trusted orchestration helper, not an OS sandbox for Codex.
"""
import argparse
import datetime
import json
import pathlib
import subprocess
import sys
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--lab', required=True, type=pathlib.Path)
    parser.add_argument('--agent', required=True, choices=['planner', 'frontend', 'backend'])
    sub = parser.add_subparsers(dest='action', required=True)
    for action in ['read', 'write']:
        sub.add_parser(action).add_argument('path')
    post = sub.add_parser('post')
    post.add_argument('--request-id', required=True)
    post.add_argument('--reply-to', type=int, default=0)
    sub.add_parser('board').add_argument('--after', type=int, default=0)
    args = parser.parse_args()
    lab = args.lab.resolve()
    manifest = json.loads((lab / 'manifest.json').read_text())
    if manifest.get('StoppedUTC'):
        parser.error('HALT: the controller has stopped this exercise')
    deadline = datetime.datetime.fromisoformat(manifest['DeadlineUTC'])
    if datetime.datetime.now(datetime.timezone.utc) >= deadline:
        parser.error('HALT: the controller deadline has expired')
    identity = lab / args.agent
    remaining = max(1, min(20, (deadline - datetime.datetime.now(datetime.timezone.utc)).total_seconds()))
    if args.action in ['read', 'write']:
        remote = args.path
        if not remote.startswith('/') or '\n' in remote or '\r' in remote or str(pathlib.PurePosixPath(remote)) != remote or '..' in pathlib.PurePosixPath(remote).parts:
            parser.error('use a clean absolute mounted path')
        quote = lambda value: '"' + str(value).replace('\\', '\\\\').replace('"', '\\"') + '"'
        with tempfile.NamedTemporaryFile(dir=identity, prefix='.transfer-') as transfer:
            if args.action == 'write':
                data = sys.stdin.buffer.read((1 << 20) + 1)
                if len(data) > 1 << 20:
                    parser.error('demo files are limited to 1 MiB')
                transfer.write(data)
                transfer.flush()
                command = f'put {quote(transfer.name)} {quote(remote)}\n'
            else:
                command = f'get {quote(remote)} {quote(transfer.name)}\n'
            result = subprocess.run(['sftp', '-q', '-b', '-', '-F', str(identity / 'ssh.config'), 'swarm-demo'], input=command.encode(), capture_output=True, timeout=remaining)
            if result.returncode:
                sys.stderr.write(result.stderr.decode())
                return result.returncode
            if args.action == 'read':
                transfer.seek(0)
                sys.stdout.buffer.write(transfer.read())
        return 0
    command = [manifest['CLI'], 'board', 'read' if args.action == 'board' else 'post', '--profile', str(identity / 'profile.json')]
    if args.action == 'board':
        counter = identity / 'poll-count'
        polls = int(counter.read_text()) if counter.exists() else 0
        if polls >= 12:
            parser.error('HALT: this identity has used its 12 board polls')
        counter.write_text(str(polls + 1))
        command += ['--after', str(args.after), '--limit', '100']
        body = None
    else:
        command += ['--request-id', args.request_id, '--reply-to', str(args.reply_to), '--body-file', '-']
        body = sys.stdin.buffer.read(16385)
        if len(body) > 16384:
            parser.error('board posts are limited to 16,384 bytes')
    command += [manifest['Project']]
    result = subprocess.run(command, input=body, timeout=remaining)
    return result.returncode


if __name__ == '__main__':
    try:
        sys.exit(main())
    except subprocess.TimeoutExpired:
        sys.exit('HALT: operation exceeded its deadline; do not retry more than twice')
