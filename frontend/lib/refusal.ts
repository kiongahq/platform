/** Whether the gateway refused a request, or no longer knows the thing. What an earlier
 * answer showed must then leave the screen. A fault of the network or the server, and
 * a request to slow down, may pass by themselves, so the last answer stays. */
export const isRefusal = (failure: unknown) => {
  const status = (failure as { status?: unknown } | null)?.status;
  return typeof status === "number" && status >= 400 && status < 500 && status !== 429;
};
