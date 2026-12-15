// Shared components. One vocabulary on every screen: the same buttons,
// fields, status marks and route line.
import type { ComponentChildren, JSX } from "preact";
import { render } from "preact";
import { useCallback, useEffect, useRef, useState } from "preact/hooks";
import { fail, toasts, type Toast } from "./lib";
import { useStore } from "./store";
import type { Deployment, Form } from "./model";

const cx = (...c: (string | false | null | undefined)[]) => c.filter(Boolean).join(" ");

// ---- buttons ----

type BtnKind = "primary" | "secondary" | "quiet" | "danger" | "onplate" | "onplate-primary";
const btnBase =
  "inline-flex items-center justify-center gap-2 whitespace-nowrap rounded-md px-3.5 py-2 text-sm font-semibold transition-colors duration-150 disabled:cursor-default disabled:opacity-50";
const btnKinds: Record<BtnKind, string> = {
  primary: "bg-mag text-white hover:bg-mag-deep",
  secondary: "border border-line-strong bg-ground text-ink hover:border-mute",
  quiet: "px-2 text-ink-2 hover:bg-sheet hover:text-ink",
  danger: "border border-line-strong bg-ground text-fail-ink hover:border-fail",
  onplate: "border border-plate-mute text-plate-ink hover:border-plate-ink",
  "onplate-primary": "bg-plate-ink text-plate hover:opacity-90",
};

type BtnProps = Omit<JSX.HTMLAttributes<HTMLButtonElement>, "onClick"> & {
  kind?: BtnKind;
  // onClick may be async: the button disables itself until it settles and
  // shows the error as a toast if it throws.
  onClick?: (e: MouseEvent) => unknown;
  busyText?: string;
};

export function Button({ kind = "secondary", class: c, onClick, busyText, children, disabled, ...rest }: BtnProps) {
  const [busy, setBusy] = useState(false);
  const click = async (e: MouseEvent) => {
    if (!onClick) return;
    const r = onClick(e);
    if (!(r instanceof Promise)) return;
    setBusy(true);
    try {
      await r;
    } catch (ex) {
      fail(ex);
    } finally {
      setBusy(false);
    }
  };
  return (
    <button type="button" {...rest} disabled={disabled || busy} aria-busy={busy} onClick={click} class={cx(btnBase, btnKinds[kind], c as string)}>
      {busy && busyText ? busyText : children}
    </button>
  );
}

export const LinkButton = ({ href, kind = "secondary", children, class: c }: { href: string; kind?: BtnKind; children: ComponentChildren; class?: string }) => (
  <a href={href} class={cx(btnBase, btnKinds[kind], "no-underline", c)}>
    {children}
  </a>
);

export const Ext = ({ href, children, class: c }: { href?: string; children?: ComponentChildren; class?: string }) =>
  href ? (
    <a href={href} target="_blank" rel="noopener noreferrer" class={cx("text-info underline decoration-1 hover:decoration-2", c)}>
      {children ?? href.replace(/^https?:\/\//, "")}
    </a>
  ) : null;

// ---- status ----

export const Mark = ({ form, small, label }: { form: Form; small?: boolean; label?: string }) => (
  <span class={cx("mark", form !== "live" && `mark-${form}`, small && "mark-sm")} role={label ? "img" : undefined} aria-label={label} aria-hidden={label ? undefined : true} />
);

const formInk: Record<Form, string> = { live: "text-live-ink", move: "text-move-ink", fail: "text-fail-ink", off: "text-mute" };

export const Status = ({ form, children }: { form: Form; children: ComponentChildren }) => (
  <span class={cx("inline-flex items-center gap-2 font-semibold", formInk[form])}>
    <Mark form={form} small />
    {children}
  </span>
);

// RouteLine draws a deployment's progress as a walked route:
// Queued → Building → Starting → Live, with a you-are-here marker.
const STOPS = ["Queued", "Building", "Starting", "Live"];
export function RouteLine({ dep, compact }: { dep: Deployment; compact?: boolean }) {
  const at = { queued: 0, building: 1, deploying: 2, ready: 3 }[dep.status as string] ?? -1;
  const failed = dep.status === "failed";
  // A failed deploy left the queue but never went live. The API doesn't
  // record which stage broke, so the route breaks after Queued, the stops
  // in between stay unreached, and the end reads "Didn't go live".
  const reached = failed ? 3 : at;
  const segment = (i: number) => (failed ? (i === 0 ? "route-failed" : "route-unreached") : i < reached ? "route-done" : "route-ahead");
  return (
    <ol class="relative grid grid-cols-4" aria-label="Deployment progress">
      {STOPS.map((s, i) => {
        const done = failed ? i === 0 : i < reached || (i === reached && dep.status === "ready");
        const here = i === reached && !done;
        return (
          <li class={cx("relative", compact ? "pt-6 text-xs" : "pt-7 text-sm", here ? "font-bold text-ink" : "text-mute")} aria-current={here ? "step" : undefined}>
            {i < STOPS.length - 1 && <span class={cx("absolute left-2 right-0 top-2", segment(i))} aria-hidden="true" />}
            <span
              aria-hidden="true"
              class={cx(
                "absolute left-0 top-0 z-[1] size-[19px] rounded-full border-[3px]",
                done ? "border-live bg-live" : here && failed ? "border-fail bg-ground" : here ? "border-move bg-ground" : "border-off bg-ground",
              )}
            />
            {here && !compact && <span class={cx("absolute -left-[5px] -top-[5px] size-[29px] rounded-full", failed ? "bg-fail-wash" : "bg-move-wash")} aria-hidden="true" />}
            <span class="relative">{s}</span>
            {here && <span class={cx("block font-normal", failed ? "text-fail-ink" : "text-move-ink")}>{failed ? "Didn't go live" : "You are here"}</span>}
          </li>
        );
      })}
    </ol>
  );
}

// Capacity: a fixed length with the limit drawn at its end.
export function Capacity({ label, used, total, format }: { label: string; used: number; total: number; format: (n: number) => string }) {
  const pct = total ? Math.min(100, (used / total) * 100) : 0;
  // The fill stays magenta: status colours mean deploy states here. A
  // nearly full resource says so in words.
  return (
    <div>
      <div class="flex justify-between gap-3 text-sm">
        <span>{label}</span>
        <span class="text-right text-mute tabular-nums">
          {format(used)} of {format(total)}
        </span>
      </div>
      <div class="relative mt-1.5 h-2.5 rounded-[2px] border border-line bg-sheet" role="meter" aria-label={label} aria-valuenow={Math.round(pct)} aria-valuemin={0} aria-valuemax={100}>
        <span class="absolute inset-y-0 left-0 rounded-[2px] bg-mag" style={{ width: `${pct}%` }} />
        <span class="absolute -right-px -top-[5px] -bottom-[5px] border-r-2 border-ink" aria-hidden="true" />
      </div>
      {pct >= 70 && <p class="mt-1.5 text-xs font-semibold">{Math.round(pct)}% full{pct >= 85 ? ", nearly out of room" : ", getting full"}</p>}
    </div>
  );
}

export const KeyPanel = () => (
  <Panel title="Key">
    <ul class="grid gap-1.5 text-sm">
      {(
        [
          ["live", "Live: running and reachable"],
          ["move", "On the way: building or starting"],
          ["fail", "Failed: needs a look"],
          ["off", "Stopped or replaced"],
        ] as [Form, string][]
      ).map(([f, t]) => (
        <li class="grid grid-cols-[2.75rem_1fr] items-center">
          <Mark form={f} />
          {t}
        </li>
      ))}
    </ul>
  </Panel>
);

// ---- layout pieces ----

export const Panel = ({ title, actions, children, class: c, flush }: { title?: ComponentChildren; actions?: ComponentChildren; children: ComponentChildren; class?: string; flush?: boolean }) => (
  <section class={cx("rounded-lg border border-line bg-ground", !flush && "px-5 py-4", c)}>
    {(title || actions) && (
      <div class={cx("mb-3 flex items-center gap-3", flush && "px-5 pt-4")}>
        {title && <h3 class="text-base font-bold">{title}</h3>}
        {actions && <div class="ml-auto flex items-center gap-2">{actions}</div>}
      </div>
    )}
    {children}
  </section>
);

export const SectionTitle = ({ children, actions }: { children: ComponentChildren; actions?: ComponentChildren }) => (
  <div class="mb-3 mt-8 flex items-end gap-3 first:mt-0">
    <h2 class="text-xs font-bold uppercase tracking-[0.06em] text-mute">{children}</h2>
    {actions && <div class="ml-auto flex items-center gap-2">{actions}</div>}
  </div>
);

export const Hint = ({ children }: { children: ComponentChildren }) => <p class="mt-2.5 max-w-[75ch] text-sm text-mute">{children}</p>;

export const Empty = ({ title, children, action, art }: { title: string; children?: ComponentChildren; action?: ComponentChildren; art?: ComponentChildren }) => (
  <div class="rounded-lg border border-dashed border-line-strong px-6 py-8 text-center">
    {art}
    <p class="font-bold">{title}</p>
    {children && <p class="mx-auto mt-1 max-w-[60ch] text-sm text-mute">{children}</p>}
    {action && <div class="mt-4 flex justify-center gap-2">{action}</div>}
  </div>
);

export const Field = ({ label, hint, children, class: c }: { label: string; hint?: ComponentChildren; children: ComponentChildren; class?: string }) => (
  <label class={cx("grid content-start gap-1.5", c)}>
    <span class="text-sm font-semibold">{label}</span>
    {children}
    {hint && <span class="text-xs text-mute">{hint}</span>}
  </label>
);

export const Input = (p: JSX.HTMLAttributes<HTMLInputElement>) => <input {...p} class={cx("field-input", p.class as string)} />;
export const Select = (p: JSX.HTMLAttributes<HTMLSelectElement>) => <select {...p} class={cx("field-input pr-8", p.class as string)} />;
export const TextArea = (p: JSX.HTMLAttributes<HTMLTextAreaElement>) => <textarea {...p} class={cx("field-input font-mono", p.class as string)} />;

export const Code = ({ children }: { children: ComponentChildren }) => <code class="rounded-sm bg-sheet px-1.5 py-0.5 font-mono text-[0.85em]">{children}</code>;

export function Tabs({ items, current }: { items: [string, string, string][]; current: string }) {
  return (
    <nav class="mb-6 flex gap-1 overflow-x-auto border-b border-line" aria-label="Sections">
      {items.map(([id, label, href]) => (
        <a
          href={href}
          aria-current={id === current ? "page" : undefined}
          class={cx(
            "-mb-px whitespace-nowrap border-b-[3px] px-3 py-2.5 text-sm font-semibold no-underline",
            id === current ? "border-mag text-ink" : "border-transparent text-mute hover:text-ink",
          )}
        >
          {label}
        </a>
      ))}
    </nav>
  );
}

export const Table = ({ head, children }: { head?: ComponentChildren[]; children: ComponentChildren }) => (
  <div class="overflow-x-auto rounded-lg border border-line">
    <table class="w-full border-collapse text-sm">
      {head && (
        <thead>
          <tr class="border-b border-line bg-sheet text-left text-xs uppercase tracking-[0.05em] text-mute">
            {head.map((h) => (
              <th class="px-4 py-2.5 font-semibold">{h}</th>
            ))}
          </tr>
        </thead>
      )}
      <tbody class="[&>tr:last-child]:border-0 [&>tr]:border-b [&>tr]:border-line [&_td]:px-4 [&_td]:py-3 [&_td]:align-middle">{children}</tbody>
    </table>
  </div>
);

export const Skeleton = ({ rows = 3 }: { rows?: number }) => (
  <div class="grid gap-3" aria-busy="true" aria-label="Loading">
    {Array.from({ length: rows }, (_, i) => (
      <div class="h-12 motion-safe:animate-pulse rounded-lg bg-sheet" style={{ animationDelay: `${i * 120}ms` }} />
    ))}
  </div>
);

export const ErrorBox = ({ error, retry }: { error: Error; retry?: () => void }) => (
  <div class="rounded-lg border border-fail bg-fail-wash px-5 py-4 text-fail-ink" role="alert">
    <p class="font-bold">Couldn't load this page</p>
    <p class="mt-1 text-sm">{error.message}</p>
    {retry && (
      <Button class="mt-3" onClick={retry}>
        Try again
      </Button>
    )}
  </div>
);

// ---- data loading ----

// useLoad fetches on mount and on deps change, and refetches every
// pollMs (when given) while the page is open and visible.
export function useLoad<T>(fn: (signal: AbortSignal) => Promise<T>, deps: unknown[], pollMs?: (data: T) => number | undefined) {
  const [state, setState] = useState<{ data?: T; error?: Error; loading: boolean }>({ loading: true });
  const fnRef = useRef(fn);
  fnRef.current = fn;
  const [tick, setTick] = useState(0);
  const reload = useCallback(() => setTick((t) => t + 1), []);
  useEffect(() => {
    const ac = new AbortController();
    let timer: number | undefined;
    fnRef
      .current(ac.signal)
      .then((data) => {
        if (ac.signal.aborted) return;
        setState({ data, loading: false });
        const ms = pollMs?.(data);
        if (ms) timer = window.setTimeout(() => !document.hidden && setTick((t) => t + 1), ms);
      })
      .catch((error) => !ac.signal.aborted && error.status !== 401 && setState((s) => ({ ...s, error, loading: false })));
    return () => {
      ac.abort();
      clearTimeout(timer);
    };
  }, [...deps, tick]);
  return { ...state, reload };
}

// ---- toasts ----

export function Toasts() {
  const list = useStore(toasts);
  return (
    <div class="pointer-events-none fixed bottom-5 right-5 z-50 grid gap-2" role="status" aria-live="polite">
      {list.map((t: Toast) => (
        <div
          key={t.id}
          class={cx(
            "pointer-events-auto max-w-sm rounded-lg px-4 py-3 text-sm shadow-[0_6px_24px_rgb(20_22_28/0.22)]",
            t.bad ? "bg-fail-ink text-white" : "bg-plate text-plate-ink",
          )}
        >
          {t.text}
        </div>
      ))}
    </div>
  );
}

// ---- confirmations ----

// confirmAction opens a native <dialog>. When typeToConfirm is set the
// user must type it (used for destroying data). Resolves true on confirm.
export function confirmAction(o: { title: string; body?: ComponentChildren; confirm: string; danger?: boolean; typeToConfirm?: string }): Promise<boolean> {
  const host = document.getElementById("dialogs")!;
  const box = document.createElement("div");
  host.append(box);
  return new Promise((resolve) => {
    const done = (v: boolean) => {
      render(null, box);
      box.remove();
      resolve(v);
    };
    render(<ConfirmDialog {...o} onDone={done} />, box);
  });
}

function ConfirmDialog({ title, body, confirm, danger, typeToConfirm, onDone }: Parameters<typeof confirmAction>[0] & { onDone: (v: boolean) => void }) {
  const ref = useRef<HTMLDialogElement>(null);
  const [typed, setTyped] = useState("");
  useEffect(() => ref.current?.showModal(), []);
  const ok = !typeToConfirm || typed === typeToConfirm;
  return (
    <dialog
      ref={ref}
      onClose={() => onDone(ref.current?.returnValue === "yes")}
      class="m-auto w-[min(30rem,calc(100vw-2rem))] rounded-lg border border-line bg-ground p-0 text-ink shadow-[0_18px_48px_rgb(20_22_28/0.3)]"
    >
      <form method="dialog" class="grid gap-4 p-6">
        <h2 class="text-xl font-bold">{title}</h2>
        {body && <div class="grid gap-2 text-sm text-ink-2">{body}</div>}
        {typeToConfirm && (
          <Field label={`Type ${typeToConfirm} to confirm`}>
            <Input value={typed} onInput={(e) => setTyped(e.currentTarget.value)} autocomplete="off" spellcheck={false} autofocus />
          </Field>
        )}
        <div class="mt-2 flex justify-end gap-2">
          <button value="no" class={cx(btnBase, btnKinds.secondary)}>
            Cancel
          </button>
          <button value="yes" disabled={!ok} class={cx(btnBase, danger ? "bg-fail-ink text-white hover:bg-fail" : btnKinds.primary)}>
            {confirm}
          </button>
        </div>
      </form>
    </dialog>
  );
}

// Copy puts text on the clipboard with feedback.
export function CopyButton({ text, label = "Copy" }: { text: string; label?: string }) {
  const [done, setDone] = useState(false);
  return (
    <Button
      kind="secondary"
      onClick={async () => {
        await navigator.clipboard.writeText(text);
        setDone(true);
        setTimeout(() => setDone(false), 1500);
      }}
    >
      {done ? "Copied" : label}
    </Button>
  );
}

export { cx };

// BrandMark is Parcelus's head (a taped box with eyes) as a solid glyph in
// currentColor, for the rail and sign-in screen. Faces are separated by
// gaps rather than outlines, and the tape and eyes are cut out, so it sits
// on any background in one colour. The full mascot lives in
// docs/brand/parcelus.svg.
export const BrandMark = ({ size = 28 }: { size?: number }) => (
  <svg width={size} height={size} viewBox="0 0 32 32" fill="currentColor" aria-hidden="true">
    <path fill-rule="evenodd" d={BRAND_FRONT} />
    <path opacity=".72" d={BRAND_LID} />
    <path opacity=".45" d={BRAND_SIDE} />
    <circle cx="8.3" cy="19.6" r="1.25" />
    <circle cx="14.7" cy="19.6" r="1.25" />
  </svg>
);

// Shared with web/public/favicon.svg and docs/brand/parcelus-icon.svg.
const BRAND_FRONT =
  "M4 12H11V15.6H13.4V12H20V28H4ZM6.2 19.2a2.8 2.8 0 1 0 5.6 0a2.8 2.8 0 1 0-5.6 0ZM12.6 19.2a2.8 2.8 0 1 0 5.6 0a2.8 2.8 0 1 0-5.6 0Z";
const BRAND_LID = "M5.5 10.5 9.5 6.5H16.5L12.5 10.5ZM14.9 10.5 18.9 6.5H26L22 10.5Z";
const BRAND_SIDE = "M21.5 12 25.5 8V24L21.5 28Z";
