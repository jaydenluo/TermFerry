const paths = {
  container: 'M2 5h16v10H2zM6 5v10m4-10v10m4-10v10',
  image: 'M4 2.5h12a1.5 1.5 0 0 1 1.5 1.5v12a1.5 1.5 0 0 1-1.5 1.5H4A1.5 1.5 0 0 1 2.5 16V4A1.5 1.5 0 0 1 4 2.5ZM2.5 14l4-4 3 3 4-5 4 5M8 6.5a1.25 1.25 0 1 1-2.5 0 1.25 1.25 0 0 1 2.5 0Z',
  ai: 'M4 5l5 5-5 5m7 0h8M16 2v6m-3-3h6',
  transfer: 'M6 17V3M2 7l4-4 4 4m4-4v14m-4-4 4 4 4-4',
  sync: 'M3 10a7 7 0 0 1 12-5l2 2m0-5v5h-5M17 10a7 7 0 0 1-12 5l-2-2m0 5v-5h5',
  backup: 'M3 5a7 3 0 1 0 14 0 7 3 0 1 0-14 0m0 0v10a7 3 0 0 0 14 0V5M3 10a7 3 0 0 0 14 0',
  pulse: 'M1 10h5l3-7 3 14 3-7h4',
  disk: 'M2 12l3-8h10l3 8v4H2zM2 12h16m-4 2h1',
  book: 'M5 2.5h11v15H5a2 2 0 0 1-2-2v-11a2 2 0 0 1 2-2ZM3 15.5a2 2 0 0 1 2-2h11M7 6h5',
  settings: 'M2 6h3m4 0h9M2 14h9m4 0h3M5 6a2 2 0 1 0 4 0 2 2 0 1 0-4 0Zm6 8a2 2 0 1 0 4 0 2 2 0 1 0-4 0Z',
  history: 'M3 10a7 7 0 1 0 2-5L3 7m0-5v5h5m2-1v5l3 1',
  plus: 'M3 10h14M10 3v14',
  arrow: 'M3 10h14m-5-5 5 5-5 5',
  back: 'M17 10H3m5-5-5 5 5 5',
  filter: 'M2 6h4m4 0h8M2 14h8m4 0h4M6 4v4h4V4zM10 12v4h4v-4z',
  search: 'M14 8.5a5.5 5.5 0 1 0-11 0 5.5 5.5 0 1 0 11 0M13 13l5 5',
  send: 'M10 17V3m-6 6 6-6 6 6',
  list: 'M8 5h10M8 10h10M8 15h10M2 5h1M2 10h1M2 15h1',
  log: 'M3 3h14v14H3zM6 7h8m-8 3h8m-8 3h4',
};

export function OpsIcon({ name, size = 16 }: { name: keyof typeof paths; size?: number }) {
  return <svg className="ops-icon" width={size} height={size} viewBox="0 0 20 20" fill="none"
    stroke="currentColor" strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d={paths[name]} />
  </svg>;
}
