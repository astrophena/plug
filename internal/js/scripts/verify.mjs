// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { execFileSync } from "node:child_process"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"
import { distDir, ensureTools, pkgRoot } from "./tools.mjs"

if (!fs.existsSync(path.join(distDir, "package.json"))) {
  throw new Error("dist/ is not built; run scripts/build.mjs first")
}

const { tsc, typeRoots } = ensureTools()
const checkDir = fs.mkdtempSync(path.join(os.tmpdir(), "plug-js-verify-"))
let tarball = ""

try {
  tarball = execFileSync("npm", ["--prefix", distDir, "pack", "--quiet"], {
    cwd: distDir,
    encoding: "utf8",
  }).trim()
  const pkgDir = path.join(checkDir, "node_modules", "@astrophena", "plug")
  fs.mkdirSync(pkgDir, { recursive: true })
  execFileSync(
    "tar",
    ["-xzf", path.join(distDir, tarball), "-C", pkgDir, "--strip-components=1"],
    { stdio: "inherit" },
  )

  const smoke = path.join(checkDir, "smoke.ts")
  fs.copyFileSync(path.join(pkgRoot, "scripts", "smoke.ts"), smoke)

  execFileSync(
    tsc,
    [
      "--ignoreConfig",
      "--noEmit",
      "--module",
      "NodeNext",
      "--moduleResolution",
      "NodeNext",
      "--target",
      "ESNext",
      "--strict",
      "--typeRoots",
      typeRoots,
      "--types",
      "node",
      smoke,
    ],
    { stdio: "inherit" },
  )
  execFileSync(process.execPath, [smoke], { stdio: "inherit" })
} finally {
  if (tarball) fs.rmSync(path.join(distDir, tarball), { force: true })
  fs.rmSync(checkDir, { recursive: true, force: true })
}
