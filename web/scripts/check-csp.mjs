// Fails the build if the output relies on anything the server's CSP
// (script-src 'self'; style-src 'self') would block: inline <script>
// bodies, <style> blocks, style="" attributes or inline event handlers.
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

const out = new URL("../../internal/web/static/", import.meta.url).pathname;
const bad = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walk(p);
    else if (p.endsWith(".html")) {
      const html = readFileSync(p, "utf8");
      for (const m of html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/g)) {
        if (!/\bsrc=/.test(m[1]) && m[2].trim()) bad.push(`${p}: inline <script>`);
      }
      if (/<style\b/.test(html)) bad.push(`${p}: <style> block`);
      if (/\sstyle="/.test(html)) bad.push(`${p}: style="" attribute`);
      if (/\son[a-z]+="/.test(html)) bad.push(`${p}: inline event handler`);
    }
  }
};
walk(out);
if (bad.length) {
  console.error("CSP check failed:\n  " + bad.join("\n  "));
  process.exit(1);
}
console.log("CSP check: no inline scripts or styles.");
