import fs from 'node:fs'
import path from 'node:path'

const defaultDir = path.resolve(import.meta.dirname, '../../gateway/internal/web/dist')
const dir = process.argv[2] ? path.resolve(process.argv[2]) : defaultDir
if (!fs.existsSync(dir)) {
  console.log(`dist-size: ${dir} not found`)
  process.exit(0)
}

const files = []
const walk = (d) => {
  for (const entry of fs.readdirSync(d, { withFileTypes: true })) {
    const p = path.join(d, entry.name)
    if (entry.isDirectory()) walk(p)
    else if (entry.isFile() && entry.name !== '.gitkeep') {
      files.push({ rel: path.relative(dir, p), size: fs.statSync(p).size })
    }
  }
}
walk(dir)

const cats = { js: 0, css: 0, fonts: 0, wasm: 0, images: 0, other: 0 }
for (const f of files) {
  const ext = path.extname(f.rel).toLowerCase()
  if (ext === '.js' || ext === '.mjs') cats.js += f.size
  else if (ext === '.css') cats.css += f.size
  else if (ext === '.woff2' || ext === '.woff' || ext === '.ttf') cats.fonts += f.size
  else if (ext === '.wasm') cats.wasm += f.size
  else if (ext === '.png' || ext === '.svg' || ext === '.ico' || ext === '.webp' || ext === '.jpg') cats.images += f.size
  else cats.other += f.size
}

const total = files.reduce((s, f) => s + f.size, 0)
const kb = (b) => `${(b / 1024).toFixed(1)} KiB`
const parts = Object.entries(cats)
  .filter(([, b]) => b > 0)
  .map(([k, b]) => `${k}=${kb(b)}`)
  .join('  ')

console.log(`dist-size: ${files.length} files, ${(total / 1024 / 1024).toFixed(2)} MiB (${total} B)`)
console.log(`  by type: ${parts}`)
for (const f of files.sort((a, b) => b.size - a.size).slice(0, 5)) {
  console.log(`  top: ${kb(f.size).padStart(10)}  ${f.rel}`)
}
