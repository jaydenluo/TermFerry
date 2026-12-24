import type { ButtonHTMLAttributes } from 'react';
import './DatabaseGridTools.css';

const paths = {
  open: 'M2 13V3h5l2 2h5v2M2 13l2-6h11l-2 6z',
  reload: 'M3 9V3h10v5M6 6h4M2 12h11m-3-3 3 3-3 3',
  plan: 'M1 2h5v4H1zM10 10h5v4h-5zM3.5 6v6H10M10 2h5v4h-5zM6 4h4',
  edit: 'M2 14l3.5-.7L14 4.8 11.2 2 2.7 10.5 2 14ZM9.5 3.7l2.8 2.8',
  run: 'M4 2l9 6-9 6Z',
  inspector: 'M1.5 2.5h13v11h-13zM9 2.5v11',
  search: 'M11 6.5A4.5 4.5 0 1 1 2 6.5a4.5 4.5 0 1 1 9 0Zm-1.3 3.2L14 14',
  refresh: 'M13 6A5.3 5.3 0 1 0 13 10m0-7v3h-3',
  add: 'M8 2v12M2 8h12',
  copy: 'M5 5h9v9H5zM2 11V2h9',
  remove: 'M2 4h12M6 2h4M4 4l1 10h6l1-10M7 7v4M9 7v4',
  filter: 'M1 2h14L9 8v5l-2 1V8z',
  pin: 'M5 2h6l-1 5 3 3H3l3-3zM8 10v5',
  unpin: 'M2 2l12 12M7 2h4l-1 4M6 7l-3 3h6M8 10v5',
  reset: 'M2 3h12v10H2zM6 3v10M10 3v10',
  fit: 'M2 5V2h3M11 2h3v3M14 11v3h-3M5 14H2v-3M5 8h6M8 5v6',
  paste: 'M6 3H3v11h10V3h-3M6 2h4v3H6zM6 8h4M6 11h3',
  undo: 'M5 3 2 6l3 3M2 6h7a4 4 0 0 1 0 8',
  import: 'M2 10v4h12v-4M8 2v8M4 6l4 4 4-4',
  export: 'M2 10v4h12v-4M8 10V2M4 6l4-4 4 4',
  query: 'M2 3l5 5-5 5M8 13h6',
  history: 'M2 6a6 6 0 1 1 0 4M2 3v3h3M8 5v3l2 2',
};

export function GridTool({ icon, label, text, ...props }: ButtonHTMLAttributes<HTMLButtonElement> & {
  icon: keyof typeof paths; label: string; text?: boolean;
}) {
  return <button type="button" className="db-grid-tool" aria-label={label} title={label} {...props}>
    <GridToolIcon icon={icon} />
    <span hidden={!text}>{label}</span>
  </button>;
}

export function GridToolIcon({ icon }: { icon: keyof typeof paths }) {
  return <svg aria-hidden="true" width="15" height="15" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.35"
    strokeLinecap="round" strokeLinejoin="round"><path d={paths[icon]} /></svg>;
}
