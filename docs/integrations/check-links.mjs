// Fail the build when a generated page links to a page, file or anchor that does not exist,
// or to a path outside `base` (ISSUE-048).
import { readdir, readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";

export function checkLinks() {
  let base = "";
  return {
    name: "check-links",
    hooks: {
      "astro:config:done": ({ config }) => {
        base = config.base.replace(/\/$/, "");
      },
      "astro:build:done": async ({ dir, logger }) => {
        const root = fileURLToPath(dir);
        const files = new Set(
          (await readdir(root, { recursive: true })).map((file) => `${base}/${file}`),
        );
        const pages = new Map();
        for (const file of files) {
          if (!file.endsWith(".html")) continue;
          const html = await readFile(root + file.slice(base.length + 1), "utf8");
          const ids = new Set([...html.matchAll(/\sid="([^"]*)"/g)].map((m) => m[1]));
          pages.set(file.replace(/index\.html$/, ""), { html, ids });
        }
        const broken = [];
        for (const [url, { html }] of pages) {
          for (const [, ref] of html.matchAll(/<(?:a|img|link|script|source)\b[^>]*?\s(?:href|src)="([^"]*)"/g)) {
            // The sitemap integration writes its file after this hook runs.
            if (/^([a-z]+:|\/\/)/i.test(ref) || ref.endsWith("/sitemap-index.xml")) continue;
            const target = new URL(ref.replaceAll("&amp;", "&"), `http://site${url}`);
            const path = decodeURIComponent(target.pathname);
            const hash = decodeURIComponent(target.hash.slice(1));
            const page = pages.get(path.endsWith("/") ? path : `${path}/`);
            if (page ? hash && hash !== "_top" && !page.ids.has(hash) : !files.has(path)) {
              broken.push(`${url} -> ${ref}`);
            }
          }
        }
        if (broken.length) throw new Error(`Broken internal links:\n${broken.join("\n")}`);
        logger.info(`internal links checked on ${pages.size} pages`);
      },
    },
  };
}
