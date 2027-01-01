// Generate only types, with no executable code from the protocol.
import { readFile, writeFile } from "node:fs/promises";
const schema = JSON.parse(await readFile("../../api/ipc/v1/protocol.schema.json", "utf8"));

function type(s) {
  if (s.$ref) return s.$ref.split("/").pop();
  if (s.oneOf) return s.oneOf.map(type).join(" | ");
  if (s.enum) return s.enum.map(v => JSON.stringify(v)).join(" | ");
  switch (s.type) {
    case "array": return "Array<" + type(s.items) + ">";
    case "object":
      if (!s.properties) return "Record<string, unknown>";
      return "{\n" + Object.entries(s.properties).map(([field, sub]) =>
        "  " + JSON.stringify(field) + (s.required?.includes(field) ? "" : "?") + ": " + type(sub) + ";"
      ).join("\n") + "\n}";
    case "integer": return "number";
    case "string": case "boolean": case "number": case "null": return s.type;
    default: return "unknown";
  }
}
const fields = Object.entries(schema.$defs).map(([name, def]) => "export type " + name + " = " + type(def) + ";");
const methods = Object.entries(schema["x-taskline"].methods).map(([name, entry]) =>
  "  " + JSON.stringify(name) + ": {params: " + type({$ref: entry.params}) + ", result: " + type({$ref: entry.result}) + "};"
);
await writeFile("src/protocol.d.ts", [...fields, "export interface Methods {", ...methods, "}"].join("\n"));
