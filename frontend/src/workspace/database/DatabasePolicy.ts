import { createContext, useContext } from 'react';

export const DatabasePolicy = createContext({ readOnly: false });
export const useDatabasePolicy = () => useContext(DatabasePolicy);
