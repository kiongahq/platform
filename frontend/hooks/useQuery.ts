"use client";
import { useCallback, useEffect, useState } from "react";
import { api, errorMessage, APIError } from "@/lib/api";
export function useQuery<T>(path: string | null, { lockOnReload = false } = {}) {
  const [revision, setRevision] = useState(0);
  const [state, setState] = useState<{
    path: string | null;
    data?: T;
    error?: string;
    status?: number;
    loading: boolean;
  }>({ path, loading: !!path });
  const reload = useCallback(() => {
    // Lock dependent actions in the same render as a completed mutation,
    // before the fetch effect starts and while the old revision is visible.
    if (lockOnReload) setState(old => old.path ? {...old, loading: true} : old);
    setRevision((value) => value + 1);
  }, [lockOnReload]);
  useEffect(() => {
    window.addEventListener("kionga:refresh", reload);
    return () => window.removeEventListener("kionga:refresh", reload);
  }, [reload]);
  useEffect(() => {
    if (!path) {
      setState({ path, loading: false });
      return;
    }
    const controller = new AbortController();
    setState((old) => ({
      path,
      data: old.path === path ? old.data : undefined,
      loading: true,
    }));
    api<T>(path, controller.signal)
      .then((data) => {
        if (!controller.signal.aborted)
          setState({ path, data, loading: false });
      })
      .catch((error) => {
        if (!controller.signal.aborted)
          setState({
            path,
            error: errorMessage(error),
            status: error instanceof APIError ? error.status : undefined,
            loading: false,
          });
      });
    return () => controller.abort();
  }, [path, revision]);
  // Until the effect above has run, the state still belongs to the previous path.
  const current = state.path === path ? state : { path, loading: !!path };
  return { ...(current as typeof state), reload, refetch: reload };
}
