import { Collection, FieldSpec } from "./types";

/**
 * Compile a collection's field specs into a compact one-line signature for the
 * system prompt. Full JSON Schema is ~200 tokens per collection; this is ~15,
 * which is what lets the entire registry ride in the prompt on every turn.
 *
 *   fuel_logs(vehicle→vehicles!, liters:num!, cost:num!, odo:num?, station:str?)
 */
export function fieldSignature(f: FieldSpec): string {
  const req = f.required ? "!" : "?";
  if (f.type === "ref") return `${f.name}→${f.ref}${req}`;
  return `${f.name}:${f.type}${req}`;
}

export function collectionDsl(c: Collection): string {
  return `${c.slug}(${c.fields.map(fieldSignature).join(", ")})`;
}

export function registryDsl(collections: Collection[]): string {
  if (collections.length === 0) return "(no collections defined yet)";
  return collections
    .map((c) => `- ${collectionDsl(c)}\n  ${c.description}`)
    .join("\n");
}
