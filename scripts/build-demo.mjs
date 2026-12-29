import { copyFile, mkdir, readFile, writeFile, lstat } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const sourceRoot = path.join(repoRoot, "internal", "web", "static");
const outputRoot = path.resolve(process.argv[2] || path.join(repoRoot, "dist", "pages"));

const relativeOutput = path.relative(path.join(repoRoot, "dist"), outputRoot);
if (!relativeOutput || relativeOutput.startsWith("..") || path.isAbsolute(relativeOutput))
  throw new Error("Demo output must be a subdirectory of this project's dist directory");
// Never recursively remove an existing directory or follow a symlink into
// another workspace. Only replace assets owned by this build.
for (let current = outputRoot; current !== repoRoot; current = path.dirname(current)) {
  const stats = await lstat(current).catch((error) => {
    if (error.code !== "ENOENT") throw error;
  });
  if (stats?.isSymbolicLink()) throw new Error("Demo path cannot include symlinks");
}
await mkdir(outputRoot, { recursive: true });

const assets = [
  "styles.css",
  "analytics.css",
  "i18n.js",
  "analytics.js",
  "app.js",
  "updates.js",
  "icon.svg",
  "favicon-32.png",
  "apple-touch-icon.png",
];
for (const file of [...assets, "index.html", ".nojekyll", "demo-api.js"]) {
  const stats = await lstat(path.join(outputRoot, file)).catch((error) => {
    if (error.code !== "ENOENT") throw error;
  });
  if (stats && (!stats.isFile() || stats.nlink !== 1)) throw new Error("Unsafe output file " + file);
}
for (const file of assets) {
  await copyFile(path.join(sourceRoot, file), path.join(outputRoot, file));
}
const book = JSON.parse(await readFile(path.join(repoRoot, "internal/pricing/catalog.json"), "utf8"));
const demo = await readFile(path.join(repoRoot, "scripts", "demo-api.js"), "utf8");
await writeFile(
  path.join(outputRoot, "demo-api.js"),
  demo.replace("__EMBEDDED_PRICE_BOOK__", () => JSON.stringify(book)),
);

let html = await readFile(path.join(sourceRoot, "index.html"), "utf8");
for (const file of assets) {
  html = html.replaceAll('"/' + file + '"', '"./' + file + '"');
}
html = html.replace(
  '  <script src="./i18n.js"></script>',
  '  <script src="./demo-api.js"></script>\n  <script src="./i18n.js"></script>',
);
await writeFile(path.join(outputRoot, "index.html"), html);
await writeFile(path.join(outputRoot, ".nojekyll"), "");

console.log(`Built synthetic GitHub Pages demo at ${outputRoot}`);
