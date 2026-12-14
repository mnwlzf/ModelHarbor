import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { api } from '@/api/endpoints';
import type { StatusResponse } from '@/api/types';
import { useAuth } from './auth';

const DEFAULT_TIME_ZONE = 'Asia/Shanghai';

interface RuntimeContextValue {
  status: StatusResponse | undefined;
  statusLoading: boolean;
  statusError: unknown;
  timeZone: string;
}

const RuntimeContext = createContext<RuntimeContextValue | null>(null);

export function RuntimeProvider({ children }: { children: ReactNode }) {
  const { authenticated } = useAuth();
  const statusQuery = useQuery({
    queryKey: ['status'],
    queryFn: api.status,
    enabled: authenticated,
    staleTime: Infinity,
    gcTime: Infinity,
    retry: false,
  });
  const [timeZone, setTimeZone] = useState(DEFAULT_TIME_ZONE);

  useEffect(() => {
    if (statusQuery.data?.timeZone) setTimeZone(statusQuery.data.timeZone);
  }, [statusQuery.data?.timeZone]);

  const value = useMemo<RuntimeContextValue>(
    () => ({
      status: statusQuery.data,
      statusLoading: statusQuery.isLoading,
      statusError: statusQuery.error,
      timeZone,
    }),
    [statusQuery.data, statusQuery.isLoading, statusQuery.error, timeZone],
  );

  return <RuntimeContext.Provider value={value}>{children}</RuntimeContext.Provider>;
}

export function useRuntime(): RuntimeContextValue {
  const value = useContext(RuntimeContext);
  if (!value) throw new Error('useRuntime must be used inside RuntimeProvider');
  return value;
}
