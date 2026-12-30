"use client";
import { useState, type ReactNode } from "react";
import { APIError, request } from "@/lib/api";
import { encode, Form, Modal, option, type RecordData } from "./shared";

const COLLECTION = "/api/v1/connections";
const SERVICES = [
  "kubernetes",
  "mlflow",
  "rustfs",
  "s3",
  "kafka",
  "langfuse",
  "prefect",
  "openfaas",
  "redis",
];

/** Addresses of the bundled Compose services: from the gateway's container,
 * and from a gateway that runs directly on the same machine. The other
 * services have no address that is the same on every installation. */
const EXAMPLES: Record<string, [string, string]> = {
  prefect: ["http://prefect-server:4200/api", "http://localhost:4200/api"],
  mlflow: ["http://mlflow:5000", "http://localhost:15000"],
  kafka: ["http://kafka-rest:8082", "http://localhost:8082"],
};
export function addressHelp(type: unknown): string {
  const example = EXAMPLES[String(type)];
  const base = "Use an address that the gateway can reach.";
  return example
    ? `${base} With the local Compose stack this is ${example[0]}, or ${example[1]} if the gateway runs outside it. Your ports can differ.`
    : base;
}

/** Form values for a stored connection. The credential itself is never
 * stored or returned by the API: secret_ref is "none" or the name of the
 * gateway variable that holds it. */
export function connectionFormValues(connection: RecordData): RecordData {
  return {
    type: connection.type ?? "",
    name: connection.name ?? "",
    endpoint: connection.endpoint ?? "",
    secret_ref: connection.secret_ref ?? "",
  };
}

/** Request body for POST (create) and PUT (replace) of a connection. */
export function connectionBody(value: RecordData): RecordData {
  return {
    type: value.type,
    name: value.name,
    endpoint: value.endpoint,
    secret_ref: String(value.secret_ref ?? "").trim(),
  };
}

/** Address that edits or removes the connection as it was shown. The gateway
 * refuses both when the record has another version by then. */
export const versioned = (shown: RecordData) =>
  `${COLLECTION}/${encode(shown.id)}?version=${encode(shown.version ?? "")}`;

/** The current record when the gateway refused a write because somebody else
 * changed the connection, otherwise undefined. */
export const overtaken = (failure: unknown): RecordData | undefined =>
  failure instanceof APIError && failure.code === "connection_changed"
    ? failure.latest
    : undefined;

/** What somebody else changed between two readings of a connection. The
 * credential reference is only said to differ: its name is not shown here. */
export function connectionChanges(before: RecordData, now: RecordData): string[] {
  const changes = [["name", "Name"], ["type", "Service"], ["endpoint", "Address"], ["status", "Status"]]
    .filter(([key]) => before[key] !== now[key])
    .map(([key, label]) => `${label}: ${before[key] || "none"}, now ${now[key] || "none"}`);
  if (before.secret_ref !== now.secret_ref) changes.push("The credential reference is a different one.");
  if (before.activated_at !== now.activated_at) changes.push("It was selected for new operations.");
  return changes;
}

/** Says what changed, and with children what the person decides now. */
export function ConnectionChanges({
  changes,
  children,
}: {
  changes: string[];
  children: ReactNode;
}) {
  if (!changes.length) return null;
  return (
    <section aria-label="What changed">
      <p>What changed since you opened this:</p>
      <ul>
        {changes.map((change) => (
          <li key={change}>{change}</li>
        ))}
      </ul>
      <p>{children}</p>
    </section>
  );
}

/**
 * Connect or edit infrastructure. With a connection it saves through PUT,
 * otherwise through POST, then runs the connection test. onSaved receives the
 * tested connection. A connection activated as a runtime keeps its service:
 * the gateway refuses to change it, and verifies a new address or credential
 * before saving it.
 *
 * An edit names the version of the record the person was shown. When somebody
 * else changed it since, the gateway saves nothing. The dialog then keeps what
 * was typed and shows what changed, and the next save is a new decision.
 */
export function InfrastructureConnectionDialog({
  connection,
  initial,
  onClose,
  onSaved,
  onRefused,
}: {
  connection?: RecordData | null;
  /** Starting values when creating, such as a component preset. */
  initial?: RecordData;
  onClose: () => void;
  onSaved: (checked: RecordData) => void;
  /** Called when somebody else changed the connection and nothing was saved. */
  onRefused?: () => void;
}) {
  // The stored record this person has seen last. After a create succeeds but
  // the test call fails, a retry must update the saved record instead of
  // creating a second one with the same name.
  const [shown, setShown] = useState<RecordData | null>(connection ?? null),
    [changes, setChanges] = useState<string[]>([]);
  const editing = Boolean(connection);
  return (
    <Modal
      title={editing ? "Edit connection" : "Connect infrastructure"}
      onClose={onClose}
    >
      <Form
        initial={connection ? connectionFormValues(connection) : initial}
        fields={[
          {
            name: "type",
            label: "Service",
            type: "select",
            options: SERVICES.map(option),
            // By the record the dialog opened with: when it was activated
            // since, a service chosen before that can still be set back.
            readOnly: Boolean(connection?.activated_at),
            help: shown?.activated_at
              ? "This connection is an active runtime, so its service cannot change. A new address or credential is verified before it is saved."
              : undefined,
          },
          { name: "name", label: "Connection name", required: true },
          {
            name: "endpoint",
            label: "Service address",
            type: "url",
            required: true,
            help: (values) => addressHelp(values.type || SERVICES[0]),
          },
          {
            name: "secret_ref",
            label: "Credential reference",
            required: true,
            help: "Use none or env:VARIABLE. Do not paste credentials.",
          },
        ]}
        submit="Save and test"
        onSubmit={async (value) => {
          const body = connectionBody(value);
          let saved: RecordData;
          try {
            saved = shown
              ? await request<RecordData>(versioned(shown), { method: "PUT", body })
              : await request<RecordData>(COLLECTION, { method: "POST", body });
          } catch (failure) {
            const latest = overtaken(failure);
            if (shown && latest) {
              setChanges(connectionChanges(shown, latest));
              setShown(latest);
              onRefused?.();
            }
            throw failure;
          }
          setShown(saved);
          setChanges([]);
          const checked = await request<RecordData>(
            `${COLLECTION}/${encode(saved.id)}/test`,
            { method: "POST", body: {} },
          );
          onSaved(checked);
        }}
        onDone={onClose}
      >
        <ConnectionChanges changes={changes}>
          Your entries are still in the form. Save again only if they should
          replace the current values.
        </ConnectionChanges>
      </Form>
    </Modal>
  );
}
