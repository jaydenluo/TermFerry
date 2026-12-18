import { createContext } from 'react';

// Reveal the existing tree without remounting the active editor.
export const RevealDatabaseDirectory = createContext<() => void>(() => {});
