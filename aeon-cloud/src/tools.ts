import Anthropic from "@anthropic-ai/sdk";
import {
  aggregateRecords,
  defineCollection,
  linkRecords,
  listCollections,
  queryRecords,
  saveRecord,
} from "./db";
import { collectionDsl } from "./dsl";
import { FieldSpec, ToolError } from "./types";

/**
 * Five generic tools, never per-domain. A fixed small tool surface beats
 * dynamically registered per-collection tools: cheaper in tokens, stable
 * for prompt caching, and every new life domain is data, not code.
 */
export const TOOLS: Anthropic.Tool[] = [
  {
    name: "define_collection",
    description:
      "Create a new collection (a structured domain like vehicles, fuel_logs, medications). " +
      "Use when the user starts tracking something no existing collection covers. " +
      "Propose the schema to the user and get their confirmation BEFORE calling this. " +
      "Prefer referencing existing collections with ref fields over duplicating data.",
    input_schema: {
      type: "object",
      properties: {
        slug: { type: "string", description: "snake_case plural name, e.g. fuel_logs" },
        description: { type: "string", description: "What this collection tracks; written for future you" },
        fields: {
          type: "array",
          description: "Field specs",
          items: {
            type: "object",
            properties: {
              name: { type: "string" },
              type: { type: "string", enum: ["str", "num", "bool", "date", "ref"] },
              required: { type: "boolean" },
              ref: { type: "string", description: "target collection slug, only for type=ref" },
              description: { type: "string" },
            },
            required: ["name", "type"],
          },
        },
      },
      required: ["slug", "description", "fields"],
    },
  },
  {
    name: "save",
    description:
      "Save a structured record into a collection. Give named entities (a vehicle, a person) a slug " +
      "so they can be referenced later; leave slug empty for event rows (a fuel fill, an expense). " +
      "Set occurred_at (ISO 8601) to when the event actually happened. " +
      "Ref fields take the target record's slug (e.g. vehicle: \"pulsar\").",
    input_schema: {
      type: "object",
      properties: {
        collection: { type: "string" },
        data: { type: "object", description: "Field values matching the collection schema" },
        slug: { type: "string", description: "Handle for named entities, e.g. \"pulsar\"" },
        occurred_at: { type: "string", description: "ISO 8601 timestamp of the event" },
        links: {
          type: "array",
          description: "Extra relations to other records",
          items: {
            type: "object",
            properties: {
              to: { type: "string", description: "\"collection:slug\" of the target record" },
              rel_type: { type: "string" },
            },
            required: ["to"],
          },
        },
      },
      required: ["collection", "data"],
    },
  },
  {
    name: "query",
    description:
      "List records from a collection. Filter values compare against record fields; " +
      "related_to (\"collection:slug\") restricts to records linked to that record. " +
      "Returns compact pipe-delimited rows.",
    input_schema: {
      type: "object",
      properties: {
        collection: { type: "string" },
        filter: {
          type: "object",
          description:
            'Field conditions: {"station": "shell"} for equality, {"cost": {"op": "gte", "value": 100}} ' +
            "for comparisons (ops: eq|ne|gt|gte|lt|lte|contains)",
        },
        related_to: { type: "string", description: "\"collection:slug\" to scope by relation" },
        since: { type: "string", description: "ISO date lower bound on occurred_at" },
        until: { type: "string", description: "ISO date upper bound on occurred_at" },
        sort: { type: "string", description: "field name, occurred_at, or created_at" },
        dir: { type: "string", enum: ["asc", "desc"] },
        limit: { type: "number", description: "max rows, default 25, cap 100" },
      },
      required: ["collection"],
    },
  },
  {
    name: "aggregate",
    description:
      "Compute a report in ONE call: count/sum/avg/min/max over a numeric field, optionally grouped " +
      "and scoped by date range, filter, or relation. Prefer this over query for totals and reports.",
    input_schema: {
      type: "object",
      properties: {
        collection: { type: "string" },
        op: { type: "string", enum: ["count", "sum", "avg", "min", "max"] },
        field: { type: "string", description: "numeric field; required unless op=count" },
        group_by: { type: "string", description: "field to group results by" },
        filter: { type: "object" },
        related_to: { type: "string" },
        since: { type: "string" },
        until: { type: "string" },
      },
      required: ["collection", "op"],
    },
  },
  {
    name: "link",
    description: "Create a relation between two existing records, e.g. link a service cost to a trip.",
    input_schema: {
      type: "object",
      properties: {
        from: { type: "string", description: "\"collection:slug\"" },
        to: { type: "string", description: "\"collection:slug\"" },
        rel_type: { type: "string", description: "default belongs_to" },
      },
      required: ["from", "to"],
    },
  },
];

export async function executeTool(
  db: D1Database,
  name: string,
  input: Record<string, unknown>
): Promise<{ content: string; isError: boolean }> {
  try {
    switch (name) {
      case "define_collection": {
        const coll = await defineCollection(
          db,
          input.slug as string,
          input.description as string,
          input.fields as FieldSpec[]
        );
        return { content: `created ${collectionDsl(coll)}`, isError: false };
      }
      case "save": {
        const res = await saveRecord(db, input as never);
        return { content: res.summary, isError: false };
      }
      case "query":
        return { content: await queryRecords(db, input as never), isError: false };
      case "aggregate":
        return { content: await aggregateRecords(db, input as never), isError: false };
      case "link":
        return {
          content: await linkRecords(db, input.from as string, input.to as string, (input.rel_type as string) ?? ""),
          isError: false,
        };
      default:
        return { content: `unknown tool "${name}"`, isError: true };
    }
  } catch (err) {
    if (err instanceof ToolError) return { content: err.message, isError: true };
    throw err;
  }
}

export { listCollections };
