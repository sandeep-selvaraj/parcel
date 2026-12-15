// Shared client plumbing: API calls, server-sent events, routing,
// formatting and toasts. All text is rendered by Preact (escaped), never
// as HTML: the API token lives in localStorage.
import { signal } from "./store";

export const TOKEN_KEY = "parcel.token";
export const token = () => localStorage.getItem(TOKEN_KEY) || "";

export class APIError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

export async function api<T = any>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Authorization: "Bearer " + token() };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch("/api/v1" + path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 401) {
    localStorage.removeItem(TOKEN_KEY);
    navigate("/login", true);
    throw new APIError(401, "Signed out");
  }
  if (res.status === 204) return null as T;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new APIError(res.status, data.error || res.statusText);
  return data as T;
}

// stream reads an SSE response with fetch (EventSource can't send an
// Authorization header) and calls onEvent(event, data).
export async function stream(path: string, signal: AbortSignal, onEvent: (event: string, data: string) => void) {
  const res = await fetch("/api/v1" + path, { headers: { Authorization: "Bearer " + token() }, signal });
  if (!res.ok || !res.body) {
    throw new APIError(res.status, (await res.json().catch(() => ({}))).error || res.statusText);
  }
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buf += value;
    let i;
    while ((i = buf.indexOf("\n\n")) >= 0) {
      const chunk = buf.slice(0, i);
      buf = buf.slice(i + 2);
      let event = "message";
      const data: string[] = [];
      for (const line of chunk.split("\n")) {
        if (line.startsWith("event: ")) event = line.slice(7);
        else if (line.startsWith("data: ")) data.push(line.slice(6));
        else if (line === "data:") data.push("");
      }
      onEvent(event, data.join("\n"));
    }
  }
}

// ---- routing ----

export const path = signal(location.pathname);

export function navigate(to: string, replace = false) {
  if (to === location.pathname + location.search) return;
  if (replace) history.replaceState(null, "", to);
  else history.pushState(null, "", to);
  path.value = location.pathname;
  window.scrollTo(0, 0);
}

addEventListener("popstate", () => (path.value = location.pathname));

// Same-origin links navigate in place; modified clicks open normally.
document.addEventListener("click", (e) => {
  const a = (e.target as Element).closest?.("a[href]") as HTMLAnchorElement | null;
  if (!a || a.target || a.origin !== location.origin || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  if (a.hasAttribute("download")) return;
  e.preventDefault();
  navigate(a.pathname + a.search);
});

export const enc = encodeURIComponent;
export const appPath = (name: string, tab = "") => `/apps/${enc(name)}${tab ? "/" + tab : ""}`;
export const dbPath = (name: string) => `/databases/${enc(name)}`;

// safeURL keeps only http(s) links from API data.
export function safeURL(u?: string) {
  try {
    const x = new URL(u || "");
    return x.protocol === "http:" || x.protocol === "https:" ? x.href : undefined;
  } catch {
    return undefined;
  }
}
export const bare = (u: string) => u.replace(/^https?:\/\//, "").replace(/\/$/, "");

// ---- formatting ----

export function ago(ts?: string | null) {
  if (!ts) return "";
  const s = (Date.now() - Date.parse(ts)) / 1000;
  const n = (v: number, unit: string) => `${v} ${unit}${v === 1 ? "" : "s"} ago`;
  if (s < 45) return "just now";
  if (s < 3600) return n(Math.max(1, Math.round(s / 60)), "minute");
  if (s < 86400) return n(Math.round(s / 3600), "hour");
  if (s < 172800) return "yesterday";
  if (s < 86400 * 30) return n(Math.round(s / 86400), "day");
  return new Date(ts).toLocaleDateString([], { day: "numeric", month: "short", year: "numeric" });
}

export const when = (ts?: string | null) => (ts ? new Date(ts).toLocaleString() : "");
export const short = (sha?: string) => (sha ? sha.slice(0, 7) : "");

export const fmt = {
  cores: (v: number) => (v >= 10 ? v.toFixed(0) : v >= 1 ? v.toFixed(1) : v.toFixed(2)),
  bytes: (v: number) => {
    const u = ["B", "KB", "MB", "GB", "TB"];
    let i = 0;
    while (v >= 1024 && i < u.length - 1) (v /= 1024), i++;
    return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${u[i]}`;
  },
  rate: (v: number) => fmt.bytes(v) + "/s",
};

export const plural = (n: number, one: string, many = one + "s") => `${n} ${n === 1 ? one : many}`;

// ---- toasts ----

export type Toast = { id: number; text: string; bad: boolean };
export const toasts = signal<Toast[]>([]);
let toastID = 0;
export function toast(text: string, bad = false) {
  const t = { id: ++toastID, text, bad };
  toasts.value = [...toasts.value.slice(-2), t];
  setTimeout(() => (toasts.value = toasts.value.filter((x) => x.id !== t.id)), bad ? 7000 : 3500);
}
export const fail = (e: unknown) => toast(e instanceof Error ? e.message : String(e), true);

// ---- who am I ----

export type Me = { id: string; email: string; role: "owner" | "member" };
let mePromise: Promise<Me> | null = null;
export const whoami = () => (mePromise ||= api<Me>("GET", "/whoami").catch((e) => ((mePromise = null), Promise.reject(e))));
export function signOut() {
  localStorage.removeItem(TOKEN_KEY);
  mePromise = null;
  navigate("/login");
}
