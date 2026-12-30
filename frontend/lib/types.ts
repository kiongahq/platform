export type Entity = Record<string, any>;
export type Identity = {
  subject: string;
  email?: string;
  roles: string[];
  services: string[];
  mode: string;
  permissions: Record<string, boolean>;
  project_ids?: string[];
  provisioned?: boolean;
  entitlements?: Entity | null;
  storage?: Entity;
  compute?: Entity;
  [key: string]: any;
};
export const isAdministrator = (identity: Identity) =>
  identity.roles.some((role) => ["admin", "operator"].includes(role));
export const hasService = (identity: Identity, service: string) =>
  isAdministrator(identity) ||
  (identity.roles.length > 0 && !identity.roles.includes("user")) ||
  identity.services.includes(service);
/** Whether the account can open JupyterLab, the IDE or a Langflow workspace. The
 * roles are read in the gateway's order: see /workspaces/ in Allowed,
 * go/internal/auth/auth.go. The user role needs its grant even beside admin. */
export function opensWorkspace(identity: Identity, service: string) {
  const holds = (...roles: string[]) =>
    identity.roles.some((role) => roles.includes(role));
  if (holds("service", "viewer")) return false;
  if (holds("user"))
    return identity.provisioned === true && identity.services.includes(service);
  return holds("admin", "operator", "engineer");
}
export const canWrite = (identity: Identity, permission: string) =>
  identity.permissions[permission] === true;
export function items<T = Entity>(value: any): T[] {
  return Array.isArray(value)
    ? value
    : Array.isArray(value?.items)
      ? value.items
      : [];
}
