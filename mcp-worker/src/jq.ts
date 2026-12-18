// jq filters on API answers, as `fic api --jq`: the real jq, in WebAssembly.
import { loadJq, type Jq } from "jq-wasm";
import { UserError } from "./fic";

let handle: Promise<Jq> | undefined;
const jq = () => (handle ??= loadJq());

// Fails when the filter does not compile, so nothing is sent with it.
export async function checkFilter(filter: string) {
  const r = (await jq()).raw(null, filter, ["-c"]);
  if (/compile error/i.test(r.stderr)) throw new UserError(`The jq filter does not compile: ${r.stderr.trim()}`);
}

// Strings come out raw, other values as compact JSON, one per line.
export async function applyFilter(json: string, filter: string): Promise<string> {
  const r = (await jq()).raw(json.trim() === "" ? "null" : json, filter, ["-r", "-c"]);
  if (r.exitCode !== 0) throw new UserError(`The jq filter failed: ${r.stderr.trim() || `exit code ${r.exitCode}`}`);
  return r.stdout.replace(/\n$/, "");
}
