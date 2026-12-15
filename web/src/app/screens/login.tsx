import { useState } from "preact/hooks";
import { TOKEN_KEY, navigate } from "../lib";
import { BrandMark, Button, Field, Input } from "../ui";

export function Login() {
  const [value, setValue] = useState("");
  const [err, setErr] = useState("");
  document.title = "Sign in · Parcel";
  const submit = async (e: Event) => {
    e.preventDefault();
    const t = value.trim();
    setErr("");
    const res = await fetch("/api/v1/whoami", { headers: { Authorization: "Bearer " + t } }).catch(() => null);
    if (!res?.ok) return setErr(res ? "That token wasn't accepted. Check it was copied in full." : "Couldn't reach the Parcel server.");
    localStorage.setItem(TOKEN_KEY, t);
    navigate("/", true);
  };
  return (
    <div class="grid min-h-dvh lg:grid-cols-[minmax(0,1fr)_minmax(0,1.1fr)]">
      <div class="hidden flex-col justify-between bg-mag p-10 text-white lg:flex">
        <span class="flex items-center gap-2.5 text-xl font-bold">
          <BrandMark size={32} />
          Parcel
        </span>
        <div>
          <img src="/parcelus.svg" alt="Parcelus, Parcel's mascot: a classical bust with a cardboard box for a head" width="200" height="200" class="mb-8 block rounded-[48px] shadow-[0_12px_32px_rgb(40_0_20/0.35)]" />
          <p class="max-w-[24ch] text-2xl font-bold leading-snug">Your apps, on your own server, kept running.</p>
        </div>
      </div>
      <main class="flex items-center justify-center px-6 py-12">
        <form onSubmit={submit} class="grid w-full max-w-md gap-5">
          <div>
            <h1 class="text-2xl font-bold">Sign in</h1>
            <p class="mt-1.5 text-ink-2">Paste the access token you were given. If you run this server, you can make one there:</p>
          </div>
          <pre class="overflow-x-auto rounded-md bg-log px-4 py-3 font-mono text-sm text-log-ink">
            sudo -u parcel parceld token create \{"\n"}  --email you@example.com --name browser
          </pre>
          <Field label="Access token">
            <Input type="password" value={value} onInput={(e) => setValue(e.currentTarget.value)} autocomplete="current-password" required autofocus aria-invalid={!!err} aria-describedby={err ? "login-err" : undefined} />
          </Field>
          {err && (
            <p id="login-err" role="alert" class="-mt-2 text-sm text-fail-ink">
              {err}
            </p>
          )}
          <Button kind="primary" type="submit" class="justify-self-start">
            Sign in
          </Button>
        </form>
      </main>
    </div>
  );
}
