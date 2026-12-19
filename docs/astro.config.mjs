// @ts-check
import { defineConfig } from "astro/config";
import starlight from "@astrojs/starlight";

import tailwindcss from "@tailwindcss/vite";

import { rehypeBaseLinks } from "./integrations/base-links.mjs";
import { checkLinks } from "./integrations/check-links.mjs";

// GitHub Pages project address of this repository. A custom domain needs `site` set to it
// and `base` set to "/"; nothing else changes (ISSUE-048).
const site = "https://ebrgr.github.io";
const base = "/TuneTrail";

// https://astro.build/config
export default defineConfig({
  integrations: [
    checkLinks(),
    starlight({
      title: "TuneTrail",
      description: "A self-hosted listening history that accepts ListenBrainz submissions.",
      favicon: "/favicon.svg",
      logo: {
        src: "./src/assets/tunetrail.png",
        replacesTitle: false,
      },
      social: [
        {
          icon: "github",
          label: "GitHub",
          href: "https://github.com/ebrgr/TuneTrail",
        },
      ],
      sidebar: [
        {
          label: "Guides",
          items: [
            // Each item here is one entry in the navigation menu.
            { label: "Installation", slug: "guides/installation" },
            { label: "Listening profiles", slug: "guides/profiles" },
            { label: "Adding users", slug: "guides/adding-users" },
            { label: "Social cards", slug: "guides/social-cards" },
            { label: "Multiuser operations", slug: "guides/multiuser-operations" },
            { label: "Importing data", slug: "guides/importing" },
            { label: "Listening history ingestion", slug: "guides/active-ingestion" },
            { label: "Metadata rules", slug: "guides/metadata-rules" },
            { label: "Setting up the scrobbler", slug: "guides/scrobbler" },
            { label: "Setting up Pano Scrobbler", slug: "guides/pano-scrobbler" },
            { label: "External collectors", slug: "guides/collectors" },
            { label: "LED displays", slug: "guides/led-displays" },
            { label: "Editing data", slug: "guides/editing" },
          ],
        },
        {
          label: "Quickstart",
          items: [
            { label: "Setup with Navidrome", slug: "quickstart/navidrome" },
          ],
        },
        {
          label: "Reference",
          items: [
            { label: "Configuration options", slug: "reference/configuration" },
            { label: "Now-playing API", slug: "reference/now-playing" },
            { label: "Recording MSID", slug: "reference/recording-msid" },
            { label: "Recording feedback", slug: "reference/recording-feedback" },
            { label: "Dashboard reading API", slug: "reference/dashboard-api" },
            { label: "ListenBrainz API coverage", slug: "reference/listenbrainz-coverage" },
          ],
        },
      ],
      customCss: [
        // Path to your Tailwind base styles:
        "./src/styles/global.css",
      ],
    }),
  ],

  site,
  base,
  markdown: { rehypePlugins: [rehypeBaseLinks(base)] },

  vite: {
    plugins: [tailwindcss()],
    // The dev server also serves the fonts the application ships in ../assets/fonts.
    server: { fs: { allow: [".", "../assets/fonts"] } },
  },
});
