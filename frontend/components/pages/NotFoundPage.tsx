/** Shown for an address without a page. The gateway sends it with status 404. */
export function NotFoundPage() {
  return (
    <div className="login-page">
      <a className="wordmark" href="/console">
        <img src="/logo.svg" alt="" width="87" height="24" />
        <strong>Kionga</strong>
      </a>
      <main className="not-found" id="main">
        <h1>Page not found</h1>
        <p>
          Kionga has no page at this address. It may be mistyped, or the link may
          come from another version.
        </p>
        <a className="button" href="/console">
          Open the console
        </a>
      </main>
    </div>
  );
}
