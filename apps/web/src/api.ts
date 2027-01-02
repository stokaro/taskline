import type { HelloResult, Methods, MutationResult, TaskDetail } from "./protocol.js";

type Session = { csrf: string; write: boolean; expires: string };
type Hello = { core: HelloResult; server_id: string; authority_epoch: number; write: boolean };
type Reply<T> = { result: T; error?: { message?: string; data?: { code: string; retryable: boolean } } };
type Input<K extends keyof Methods> = Omit<Methods[K]["params"], "workspace_id" | "idempotency_key">;
type Mutation = { [K in keyof Methods]: Methods[K]["result"] extends MutationResult ? K : never }[keyof Methods];

export class Refused extends Error {
  constructor(public code: string, message: string, public retry = false) { super(message); }
}

let csrf = "";
let binding = "";
let workspace = "";
let methods: string[] = [];
let login = 0;
const uncertain = new Map<string, string>();
export let writable = false;
export let confirmed = 0;
export const sessionID = () => login;

export function reset() {
  login++;
  workspace = binding = csrf = "";
  methods = [];
  writable = false;
  uncertain.clear();
}

async function request<T>(path: string, method: string, body?: string, token?: string): Promise<T> {
  const started = login;
  const headers = new Headers();
  if (body) headers.set("Content-Type", "application/json");
  if (token) headers.set("Authorization", "Bearer " + token);
  if (csrf && method !== "GET") headers.set("X-Taskline-Csrf", csrf);
  if (binding && (path === "command" || path === "push")) headers.set("X-Taskline-Authority", binding);
  const response = await fetch("/api/v1/" + path, {
    method, headers, body, credentials: "same-origin", mode: "same-origin", cache: "no-store",
    redirect: "error", signal: AbortSignal.timeout(25000)
  });
  const reply = response.status === 204 ? undefined : await response.json();
  if (started !== login) throw new Refused("expired", "The session changed.");
  if (response.status === 401) throw new Refused("signin", "Sign in again to continue.");
  if (response.status === 409) throw new Refused("signin", "The server changed. Sign in again.");
  if (response.status === 410) throw new Refused("gone", "This browser subscription or reminder has expired. Reopen settings.");
  if (response.status === 403) throw new Refused("forbidden", "This session cannot make that change.");
  if (response.status === 429) throw new Refused("busy", "Too many requests. Try again shortly.", true);
  if (!response.ok) throw new Refused("request", "The server could not finish this request.", response.status >= 500);
  return reply;
}

export async function connect(token?: string) {
  const session = await request<Session>("session", token ? "POST" : "GET", undefined, token);
  csrf = session.csrf;
  const hello = await request<Hello>("hello", "GET");
  if (hello.core.api.major !== 1 || hello.core.workspaces.length !== 1 || !hello.server_id || !hello.authority_epoch) {
    throw new Refused("version", "This server does not support the single-owner web client.");
  }
  workspace = hello.core.workspaces[0].id;
  binding = hello.server_id + "/" + hello.authority_epoch;
  methods = hello.core.methods;
  writable = hello.write && session.write;
  return session;
}

export async function signOut() {
  await request("session", "DELETE");
  reset();
}

export async function read<K extends keyof Methods>(method: K, input: Input<K>, key?: string): Promise<Methods[K]["result"]> {
  if (!workspace || !methods.includes(method)) throw new Refused("unavailable", "This method is unavailable for your session.");
  const params = { ...input, workspace_id: workspace, idempotency_key: key };
  const reply = await request<Reply<Methods[K]["result"]>>("command", "POST", JSON.stringify({method, params}));
  if (reply.error) {
    const code = reply.error.data?.code ?? "request";
    const text = code === "revision_conflict" ? "This changed elsewhere. Copy your edits and reopen it to see the latest version."
      : reply.error.message ?? "The server refused this change.";
    throw new Refused(code, text, reply.error.data?.retryable);
  }
  return reply.result;
}

// While the acknowledgement is uncertain, retries of the identical intent
// reuse the same key. No task text or authorization is put in browser storage.
export async function write<K extends Mutation>(method: K, input: Input<K>): Promise<MutationResult> {
  if (!writable) throw new Refused("reader", "This is a read-only session.");
  const signature = JSON.stringify([binding, workspace, method, input]);
  const key = uncertain.get(signature) ?? crypto.randomUUID();
  uncertain.set(signature, key);
  try {
    const result = await read(method, input, key);
    uncertain.delete(signature);
    confirmed++;
    return result;
  } catch (error) {
    if (error instanceof Refused && !error.retry) uncertain.delete(signature);
    throw error;
  }
}

export function plan(task: TaskDetail) {
  const revisions = (task.reminders ?? []).map(r => r.id + "/" + r.revision).sort();
  return {id: task.id, expected_plan: task.revision + ":" + revisions.join(",")};
}

export function pushCommand(body: {action:"status"|"subscribe"|"test"|"remove"|"open", device:string,
    subscription?: Pick<PushSubscriptionJSON,"endpoint"|"keys">, expires?:number, receipt?:string}) {
  if (!binding) throw new Refused("signin", "Sign in again to continue.");
  return request<{key?:string,active:boolean,matches?:boolean,task?:string}>("push","POST",JSON.stringify(body));
}
