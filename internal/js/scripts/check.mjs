import { execFileSync } from "node:child_process"
import { ensureBiome, ensureTools, pkgRoot } from "./tools.mjs"

let fix = false
for (let i = 2; i < process.argv.length; i++) {
  if (process.argv[i] === "--fix") {
    fix = true
  } else {
    throw new Error(`unknown argument: ${process.argv[i]}`)
  }
}

const biome = ensureBiome()
const { tsc, typeRoots } = ensureTools()

const biomeArgs = ["check"]
if (fix) biomeArgs.push("--write")
execFileSync(biome, biomeArgs, { cwd: pkgRoot, stdio: "inherit" })

execFileSync(
  tsc,
  ["-p", "tsconfig.json", "--typeRoots", typeRoots, "--types", "node"],
  { cwd: pkgRoot, stdio: "inherit" },
)
