// Markdown authors write links from the site root ("/guides/profiles/"). Astro does not add
// the configured `base` to them, so this rehype plugin does. Hosting under a sub-path or at a
// domain root then only needs `site` and `base` to change (ISSUE-048).
export function rehypeBaseLinks(base) {
  const prefix = base.replace(/\/$/, "");
  const visit = (node) => {
    if (node.tagName === "a") {
      const href = node.properties?.href;
      if (typeof href === "string" && href.startsWith("/") && !href.startsWith("//")) {
        node.properties.href = prefix + href;
      }
    }
    node.children?.forEach(visit);
  };
  return () => visit;
}
