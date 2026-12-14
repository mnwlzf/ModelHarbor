import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { clearToken, getToken, setToken } from '@/api/client';
import { queryClient } from '@/lib/query-client';

interface AuthContextValue {
  token: string | null;
  authenticated: boolean;
  signIn: (token: string) => void;
  signOut: () => void;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [token, setTokenState] = useState<string | null>(() => getToken());

  useEffect(() => {
    const onUnauthorized = () => {
      setTokenState(null);
      queryClient.clear();
    };
    window.addEventListener('mh:unauthorized', onUnauthorized);
    return () => window.removeEventListener('mh:unauthorized', onUnauthorized);
  }, []);

  const signIn = useCallback((value: string) => {
    const trimmed = value.trim();
    setToken(trimmed);
    queryClient.clear();
    setTokenState(trimmed);
  }, []);

  const signOut = useCallback(() => {
    clearToken();
    queryClient.clear();
    setTokenState(null);
  }, []);

  const value = useMemo<AuthContextValue>(
    () => ({ token, authenticated: !!token, signIn, signOut }),
    [token, signIn, signOut],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const value = useContext(AuthContext);
  if (!value) throw new Error('useAuth must be used inside AuthProvider');
  return value;
}
