/** Design tokens of OpenSI Health. Built with the standalone Tailwind CLI:
 *  make css   (no Node needed) */
module.exports = {
  content: ["./web/templates/*.html", "./web/static/charts.js", "./internal/web/*.go", "./internal/account/*.go"],
  theme: {
    extend: {
      colors: {
        ground: "#EEF3F1", surface: "#FAFCFB", foot: "#E6EDEA",
        line: { DEFAULT: "#D9E3E0", soft: "#E3EAE8", strong: "#C9D6D2" },
        ink: { DEFAULT: "#17262A", 2: "#2C3D3A", 3: "#3C4E4B" },
        sub: "#4D5F5C",
        accent: { DEFAULT: "#2F6B5E", dark: "#1E4A40", soft: "#9DBFB5" },
        tint: "#DDEBE6", mint: "#9FD8C0",
        night: { DEFAULT: "#17262A", text: "#E8F0ED", sub: "#B5C6C1", soft: "#CFE0DA", code: "#CFE3DC", chip: "#2F4E47" },
        ok: { DEFAULT: "#2E7D5B", bg: "#DCEFE5", fg: "#1F5A40", bar: "#7FB89B" },
        degraded: { DEFAULT: "#B7791F", bg: "#F6EAD2", fg: "#7A4F0A", bar: "#D9A54A" },
        partial: { DEFAULT: "#C9743F", bg: "#F6E1D4", fg: "#8A3D14", bar: "#C9743F" },
        major: { DEFAULT: "#B33A3A", bg: "#F5DADA", fg: "#7F2323", bar: "#B33A3A" },
        nodata: { DEFAULT: "#7C8A87", bg: "#E4E9E7", fg: "#4D5F5C", bar: "#CBD5D2" },
        official: { DEFAULT: "#3B6C8F", bg: "#E6E9F2", fg: "#2E3A5C" },
        crowd: { bg: "#F1E9DF", fg: "#5C4126" },
      },
      fontFamily: {
        head: ["Outfit", "system-ui", "sans-serif"],
        body: ["DM Sans", "system-ui", "sans-serif"],
        mono: ["JetBrains Mono", "ui-monospace", "monospace"],
      },
      maxWidth: { page: "1200px" },
      boxShadow: {
        card: "0 1px 2px rgba(23,38,42,0.04), 0 12px 40px rgba(23,38,42,0.06)",
        lift: "0 12px 40px rgba(23,38,42,0.06)",
        seg: "0 1px 3px rgba(23,38,42,0.12)",
      },
    },
  },
  // Status classes are built from the status slug at run time, so the scanner
  // cannot see them in the templates.
  safelist: [{ pattern: /^(pill|dot|bar|text-st)-(operational|degraded|partial-outage|major-outage|no-data|ok|partial|major|nodata|tint)$/ }, "notice-ok", "notice-warn"],
  plugins: [],
};
