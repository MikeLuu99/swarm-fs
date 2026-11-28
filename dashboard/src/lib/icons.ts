export const icons: Record<string, string[]> = {
  messages: ['M21 11a8 8 0 0 1-8 8H7l-5 3 2-6a8 8 0 0 1-1-5 8 8 0 0 1 8-8h2a8 8 0 0 1 8 8Z', 'M7 9h10M7 13h7'],
  grid: ["M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z"],
  users: [
    "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2",
    "M16 3a4 4 0 0 1 0 8M22 21v-2a4 4 0 0 0-3-3.87",
    "M13 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0",
  ],
  shield: ["M12 22s8-4 8-11V5l-8-3-8 3v6c0 7 8 11 8 11Z", "m9 12 2 2 4-4"],
  key: [
    "M7.5 15a5.5 5.5 0 1 1 4.9-8L22 7v4h-3v3h-4l-2.6-2A5.5 5.5 0 0 1 7.5 15Z",
  ],
  folder: [
    "M3 7a2 2 0 0 1 2-2h5l2 2h7a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z",
  ],
  terminal: ["m5 7 5 5-5 5M13 17h6", "M3 3h18v18H3z"],
  arrow: ["M5 12h14m-6-6 6 6-6 6"],
  chevron: ["m9 5 7 7-7 7"],
  plus: ["M12 5v14M5 12h14"],
  search: ["m21 21-5-5", "M18 10a8 8 0 1 1-16 0 8 8 0 0 1 16 0"],
  check: ["m5 12 4 4L19 6"],
  close: ["m6 6 12 12M6 18 18 6"],
  edit: ["m16 3 5 5-12 12-6 1 1-6Z", "m14 5 5 5"],
  trash: ["M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7M14 10v7"],
  refresh: [
    "M20 7v5h-5M4 17v-5h5",
    "M6 7a7 7 0 0 1 12-2l2 3M4 16l2 3a7 7 0 0 0 12-2",
  ],
  lock: ["M5 11h14v10H5zM8 11V7a4 4 0 0 1 8 0v4M12 15v2"],
  settings: [
    "M12 8a4 4 0 1 1 0 8 4 4 0 0 1 0-8",
    "m9 3 1-1h4l1 3 3 1 3-1 2 4-2 3 1 3-3 2-3-1-2 3H9l-1-3-3-1-3 1-1-4 2-3-1-3 3-2 3 1Z",
  ],
  logout: ["M9 3H3v18h6M9 12h12m-5-5 5 5-5 5"],
  book: [
    "M4 3h7v17H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2ZM13 3h7a2 2 0 0 1 2 2v13a2 2 0 0 1-2 2h-7Z",
  ],
  clock: ["M12 7v5l3 2", "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0"],
  globe: [
    "M2 12h20M12 2a18 18 0 0 1 0 20 18 18 0 0 1 0-20",
    "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0",
  ],
  info: ["M12 11v6M12 7h.01", "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0"],
};

export function icon(name: string, className = ""): string {
  return `<svg class="icon ${className}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${(icons[name] ?? icons.folder).map((d) => `<path d="${d}"/>`).join("")}</svg>`;
}
