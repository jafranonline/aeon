import { FieldSpec, ToolError } from "./types";

const SLUG_RE = /^[a-z][a-z0-9_]{1,63}$/;

export function assertSlug(value: string, what: string): void {
  if (!SLUG_RE.test(value)) {
    throw new ToolError(
      `${what} "${value}" is invalid: use lowercase letters, digits and underscores (e.g. "fuel_logs").`
    );
  }
}

export function validateFieldSpecs(fields: FieldSpec[]): void {
  if (!Array.isArray(fields) || fields.length === 0) {
    throw new ToolError("fields must be a non-empty array");
  }
  const seen = new Set<string>();
  for (const f of fields) {
    assertSlug(f.name, "field name");
    if (seen.has(f.name)) throw new ToolError(`duplicate field "${f.name}"`);
    seen.add(f.name);
    if (!["str", "num", "bool", "date", "ref"].includes(f.type)) {
      throw new ToolError(`field "${f.name}": unknown type "${f.type}" (use str|num|bool|date|ref)`);
    }
    if (f.type === "ref" && !f.ref) {
      throw new ToolError(`field "${f.name}": type "ref" requires "ref" naming the target collection`);
    }
  }
}

/**
 * Validate a record's data against a collection's field specs.
 * Returns machine-readable per-field errors so the model can self-correct in one retry.
 * Ref fields are validated for shape here; resolution happens in the data layer.
 */
export function validateData(fields: FieldSpec[], data: Record<string, unknown>): void {
  const errors: Record<string, string> = {};
  const known = new Map(fields.map((f) => [f.name, f]));

  for (const key of Object.keys(data)) {
    if (!known.has(key)) {
      errors[key] = `unknown field; allowed: ${fields.map((f) => f.name).join(", ")}`;
    }
  }

  for (const f of fields) {
    const v = data[f.name];
    if (v === undefined || v === null) {
      if (f.required) errors[f.name] = "required, got null";
      continue;
    }
    switch (f.type) {
      case "str":
      case "ref":
        if (typeof v !== "string") errors[f.name] = `expected string, got ${typeof v}`;
        break;
      case "num":
        if (typeof v !== "number" || Number.isNaN(v)) errors[f.name] = `expected number, got ${typeof v}`;
        break;
      case "bool":
        if (typeof v !== "boolean") errors[f.name] = `expected boolean, got ${typeof v}`;
        break;
      case "date":
        if (typeof v !== "string" || Number.isNaN(Date.parse(v))) {
          errors[f.name] = "expected ISO 8601 date string (e.g. 2026-07-03 or 2026-07-03T14:30:00Z)";
        }
        break;
    }
  }

  if (Object.keys(errors).length > 0) {
    throw new ToolError("validation failed: " + JSON.stringify(errors));
  }
}
