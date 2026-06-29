// Installs the DraftPilot Chrome Native Messaging host manifest for the current
// user, so Chrome can launch the host on demand (no server port required).
//
// Usage:
//   node native-host/install.js                 # uses compiled dist/native-host.js (run `npm run build` first)
//   node native-host/install.js --dev            # runs src/native-host.ts via tsx (no build needed)
//   node native-host/install.js --extension-id=<id>
//
// The extension ID defaults to DraftPilot's fixed ID (derived from the public
// `key` in extension/manifest.json). Override it if you repackaged the extension
// with a different key, or set DRAFTPILOT_EXTENSION_ID.
import os from "node:os";
import fs from "node:fs";
import path from "node:path";
import process from "node:process";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const HOST_NAME = "com.draftpilot.host";
const DEFAULT_EXTENSION_ID = "gmfmgdnpejmnpaeddkbefajafmfgecbp";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const serverDir = path.resolve(__dirname, "..");
const distEntry = path.join(serverDir, "dist", "native-host.js");
const srcEntry = path.join(serverDir, "src", "native-host.ts");
const tsxCli = path.join(serverDir, "node_modules", "tsx", "dist", "cli.mjs");

const args = process.argv.slice(2);
const dev = args.includes("--dev");
const idArg = args.find((a) => a.startsWith("--extension-id="));
const extensionId =
  (idArg ? idArg.split("=")[1] : process.env.DRAFTPILOT_EXTENSION_ID) ||
  DEFAULT_EXTENSION_ID;

const nodeBin = process.execPath; // absolute path — GUI-launched Chrome has a minimal PATH

function fail(msg) {
  console.error(`\n✖ ${msg}\n`);
  process.exit(1);
}

if (dev) {
  if (!fs.existsSync(tsxCli)) fail(`tsx not found at ${tsxCli}. Run: npm install`);
  if (!fs.existsSync(srcEntry)) fail(`Missing ${srcEntry}`);
} else if (!fs.existsSync(distEntry)) {
  fail(`Missing ${distEntry}. Build first with: npm run build (or use --dev)`);
}

// ---- 1. Write the launcher (bakes in the absolute node path) ----
const isWindows = process.platform === "win32";
const launcherPath = path.join(
  __dirname,
  isWindows ? "run-host.bat" : "run-host.sh"
);
const entryArgs = dev
  ? `"${tsxCli}" "${srcEntry}"`
  : `--no-warnings=ExperimentalWarning "${distEntry}"`;

if (isWindows) {
  fs.writeFileSync(
    launcherPath,
    `@echo off\r\n"${nodeBin}" ${entryArgs} %*\r\n`,
    "utf8"
  );
} else {
  fs.writeFileSync(
    launcherPath,
    `#!/bin/sh\nexec "${nodeBin}" ${entryArgs}\n`,
    "utf8"
  );
  fs.chmodSync(launcherPath, 0o755);
}

// ---- 2. Build the native messaging host manifest ----
const manifest = {
  name: HOST_NAME,
  description: "DraftPilot native messaging host",
  path: launcherPath,
  type: "stdio",
  allowed_origins: [`chrome-extension://${extensionId}/`],
};
const manifestJson = JSON.stringify(manifest, null, 2);

// ---- 3. Install into each browser's NativeMessagingHosts location ----
const home = os.homedir();

function unixTargets() {
  if (process.platform === "darwin") {
    const base = path.join(home, "Library", "Application Support");
    return [
      path.join(base, "Google", "Chrome"),
      path.join(base, "Chromium"),
      path.join(base, "Microsoft Edge"),
    ];
  }
  // linux
  const base = path.join(home, ".config");
  return [
    path.join(base, "google-chrome"),
    path.join(base, "chromium"),
    path.join(base, "microsoft-edge"),
  ];
}

const written = [];

if (isWindows) {
  // Windows registers the manifest path in the registry (HKCU).
  const manifestPath = path.join(__dirname, `${HOST_NAME}.json`);
  fs.writeFileSync(manifestPath, manifestJson, "utf8");
  const regRoots = [
    "HKCU\\Software\\Google\\Chrome\\NativeMessagingHosts",
    "HKCU\\Software\\Microsoft\\Edge\\NativeMessagingHosts",
  ];
  for (const root of regRoots) {
    try {
      execFileSync(
        "reg",
        ["add", `${root}\\${HOST_NAME}`, "/ve", "/t", "REG_SZ", "/d", manifestPath, "/f"],
        { stdio: "ignore" }
      );
      written.push(`${root}\\${HOST_NAME}`);
    } catch {
      // Browser not installed / key not writable — skip.
    }
  }
  if (written.length === 0) {
    // Always at least register Chrome so first install works.
    try {
      execFileSync(
        "reg",
        [
          "add",
          `${regRoots[0]}\\${HOST_NAME}`,
          "/ve",
          "/t",
          "REG_SZ",
          "/d",
          manifestPath,
          "/f",
        ],
        { stdio: "ignore" }
      );
      written.push(`${regRoots[0]}\\${HOST_NAME}`);
    } catch (e) {
      fail(`Failed to write registry key: ${e.message}`);
    }
  }
} else {
  const candidates = unixTargets();
  // Install into every browser dir that already exists; if none exist, default
  // to Chrome (create it) so a fresh setup still works.
  let existing = candidates.filter((dir) => fs.existsSync(dir));
  if (existing.length === 0) existing = [candidates[0]];
  for (const browserDir of existing) {
    const hostsDir = path.join(browserDir, "NativeMessagingHosts");
    fs.mkdirSync(hostsDir, { recursive: true });
    const target = path.join(hostsDir, `${HOST_NAME}.json`);
    fs.writeFileSync(target, manifestJson, "utf8");
    written.push(target);
  }
}

console.log("\n✔ DraftPilot native messaging host installed");
console.log(`  mode:        ${dev ? "dev (tsx src)" : "build (dist)"}`);
console.log(`  launcher:    ${launcherPath}`);
console.log(`  extension:   chrome-extension://${extensionId}/`);
console.log(`  registered:`);
for (const w of written) console.log(`               ${w}`);
console.log(
  "\nReload the DraftPilot extension in chrome://extensions and reopen the side panel.\n"
);
