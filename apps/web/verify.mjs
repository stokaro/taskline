import { mkdir, readFile, readdir, writeFile } from "node:fs/promises";
const destination = "../../internal/core/server/web";
const publish = process.argv.includes("--publish");
if (publish) await mkdir(destination, {recursive: true});
const sources = (await readdir("dist")).filter(file => file.endsWith(".js")).map(file => ["dist", file]);
for (const name of ["index.html", "style.css", "mark.svg"]) sources.push(["src", name]);
for (const [dir, name] of sources) {
  const built = await readFile(dir + "/" + name);
  const target = destination + "/" + name;
  if (publish) await writeFile(target, built);
  else if (!built.equals(await readFile(target))) throw new Error("Run npm run publish-assets and commit " + target);
}
for (const file of await readdir(destination)) {
  if (!sources.some(([, name]) => name === file)) throw new Error("Obsolete asset " + file);
}
