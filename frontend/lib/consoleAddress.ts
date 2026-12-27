/** The address of a console page. It holds only where the person goes, so a search or a
 * filter of the page before never comes along. */
export function consoleAddress(target: string, id = "", project = "") {
  const query = new URLSearchParams();
  if (project) query.set("project", project);
  if (id) query.set("resource", id);
  return `${target === "overview" ? "/console" : `/console/${target}`}${query.size ? `?${query}` : ""}`;
}
