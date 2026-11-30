// Disposable policy-only server. No Docker, .env, PostgreSQL, or R2 access.
import { generateKeyPairSync } from "node:crypto";
import { mkdtempSync, mkdirSync, writeFileSync, rmSync, realpathSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { execFileSync, spawn } from "node:child_process";

const root = fileURLToPath(new URL("../../", import.meta.url));
const temp = realpathSync(mkdtempSync(join(tmpdir(), "anton-dashboard-test-")));
const der = generateKeyPairSync("ed25519").publicKey.export({
  type: "spki",
  format: "der",
});
const field = (value) => {
  const bytes = Buffer.from(value);
  const length = Buffer.alloc(4);
  length.writeUInt32BE(bytes.length);
  return Buffer.concat([length, bytes]);
};
const key = `ssh-ed25519 ${Buffer.concat([field("ssh-ed25519"), field(der.subarray(-32))]).toString("base64")} disposable-test`;
const policy = {
  Listen: "127.0.0.1:2222",
  HostKeyFile: "/run/anton-fs/host_key",
  WorkerExecutable: "/usr/local/bin/anton-fs",
  MaxSessionSeconds: 3600,
  MaxConnections: 64,
  Runner: {
    Executable: "/usr/bin/bwrap",
    CgroupParent: "/sys/fs/cgroup/anton-fs-tasks",
  },
  BoardServiceSocket: join(temp, "board.sock"),
  Board: { Directory: join(temp, "boards"), Namespace: "browser-test" },
  Users: {
    alice: { PublicKeys: [key], Projects: { acme: ["frontend-developer"] } },
    bob: { PublicKeys: [key], Projects: { acme: ["backend-developer"] } },
  },
  Projects: {
    acme: {
      Root: "/srv/juicefs/agent-data",
      RunsRoot: "/srv/juicefs/agent-runs",
      RuntimeRoot: "/srv/agent-runtime",
      Identity: { UID: 1000, GID: 1000 },
      Limits: { MemoryBytes: 536870912, PIDs: 64, CPUQuota: 100000 },
      Roles: {
        "frontend-developer": [
          {
            Path: "project/frontend",
            Target: "/project/frontend",
            Writable: true,
          },
        ],
        "backend-developer": [
          {
            Path: "project/frontend",
            Target: "/project/frontend",
            Writable: false,
          },
          {
            Path: "project/backend",
            Target: "/project/backend",
            Writable: true,
          },
        ],
      },
    },
  },
};
writeFileSync(join(temp, "policy.json"), JSON.stringify(policy), {
  mode: 0o600,
});
mkdirSync(resolve("test-results"), { recursive: true });
writeFileSync(resolve("test-results/public-key.txt"), key, { mode: 0o600 });
execFileSync("go", ["build", "-o", join(temp, "anton"), "."], { cwd: root });
const board = spawn(join(temp, "anton"), ["board", "serve", "--config", join(temp, "policy.json")], {
  cwd: root, stdio: ["ignore", "ignore", "pipe"],
});
board.stderr.on("data", (chunk) => process.stderr.write(chunk));
for (let attempt = 0; !existsSync(policy.BoardServiceSocket); attempt++) {
  if (attempt > 200 || board.exitCode !== null) throw new Error("Board service did not start");
  await new Promise((resolve) => setTimeout(resolve, 10));
}
const child = spawn(
  join(temp, "anton"),
  [
    "dashboard",
    "--config",
    join(temp, "policy.json"),
    "--listen",
    "127.0.0.1:8788",
    "--assets",
    join(root, "dashboard/dist"),
  ],
  { cwd: root, stdio: ["ignore", "pipe", "pipe"] },
);
let output = "";
child.stdout.on("data", (chunk) => {
  output += chunk.toString();
  const code = output.match(/Local admin access code: (\S+)/)?.[1];
  if (code)
    writeFileSync(resolve("test-results/access.secret"), code, { mode: 0o600 });
});
child.stderr.on("data", (chunk) => process.stderr.write(chunk));
child.on("exit", (code) => {
  let finished = false;
  const finish = () => {
    if (finished) return;
    finished = true;
    board.kill("SIGKILL");
    rmSync(temp, { recursive: true, force: true });
    process.exit(code ?? 0);
  };
  board.once("exit", finish);
  board.kill("SIGTERM");
  if (board.exitCode !== null) finish();
  setTimeout(finish, 2000).unref();
});
for (const signal of ["SIGTERM", "SIGINT"])
  process.on(signal, () => child.kill("SIGTERM"));
