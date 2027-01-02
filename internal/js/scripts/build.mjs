// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { execFileSync } from "node:child_process"
import fs from "node:fs"
import path from "node:path"
import { distDir, ensureTools, pkgRoot } from "./tools.mjs"

let version
for (let i = 2; i < process.argv.length; i++) {
  if (process.argv[i] === "--version") {
    version = process.argv[++i]
    if (!version) throw new Error("--version requires a value")
  } else {
    throw new Error(`unknown argument: ${process.argv[i]}`)
  }
}

const { tsc, typeRoots } = ensureTools()

fs.rmSync(distDir, { recursive: true, force: true })
execFileSync(
  tsc,
  ["-p", "tsconfig.build.json", "--typeRoots", typeRoots, "--types", "node"],
  { cwd: pkgRoot, stdio: "inherit" },
)

for (const name of fs.readdirSync(distDir)) {
  if (!name.endsWith(".d.ts")) continue
  const file = path.join(distDir, name)
  const src = fs.readFileSync(file, "utf8")
  fs.writeFileSync(
    file,
    src.replace(/(from\s+["']\.\/[^"']+)\.ts(["'])/g, "$1.js$2"),
  )
}

for (const name of ["README.md", "LICENSE.md"]) {
  fs.copyFileSync(path.join(pkgRoot, name), path.join(distDir, name))
}

const pkg = JSON.parse(
  fs.readFileSync(path.join(pkgRoot, "package.json"), "utf8"),
)
if (version) pkg.version = version
delete pkg.scripts
pkg.files = ["*.js", "*.d.ts"]
pkg.exports = Object.fromEntries(
  Object.entries(pkg.exports).map(([key, target]) => {
    const base = target.replace(/^\.\/src\//, "./").replace(/\.ts$/, "")
    return [key, { types: `${base}.d.ts`, default: `${base}.js` }]
  }),
)
fs.writeFileSync(
  path.join(distDir, "package.json"),
  JSON.stringify(pkg, null, 2) + "\n",
)
