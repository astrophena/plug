// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { execFileSync, spawnSync } from "node:child_process"
import fs from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"

export const pkgRoot = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "..",
)
export const distDir = path.join(pkgRoot, "dist")
const toolsDir = path.join(pkgRoot, ".tools")

function installTool(...packages) {
  fs.mkdirSync(toolsDir, { recursive: true })
  const pkgFile = path.join(toolsDir, "package.json")
  if (!fs.existsSync(pkgFile)) {
    fs.writeFileSync(pkgFile, '{"private":true}\n')
  }
  execFileSync(
    "npm",
    ["--prefix", toolsDir, "install", "--silent", ...packages],
    {
      cwd: pkgRoot,
      stdio: "inherit",
    },
  )
}

export function ensureTools() {
  const tsc = path.join(toolsDir, "node_modules", ".bin", "tsc")
  const typeRoots = path.join(toolsDir, "node_modules", "@types")
  if (!fs.existsSync(tsc) || !fs.existsSync(path.join(typeRoots, "node"))) {
    installTool("typescript", "@types/node")
  }
  return { tsc, typeRoots }
}

export function ensureBiome() {
  if (spawnSync("biome", ["--version"], { stdio: "ignore" }).status === 0) {
    return "biome"
  }
  const biome = path.join(toolsDir, "node_modules", ".bin", "biome")
  if (!fs.existsSync(biome)) {
    installTool("@biomejs/biome")
  }
  return biome
}
