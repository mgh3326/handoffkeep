// Shape checks for the payloads the console reads. A parser runs inside
// parsePayload, which names the payload in the error; the field readers throw
// on a wrong type unless their name starts with "loose".
//
//   reader             absent       null         wrong type
//   text, num, bool    throws       throws       throws
//   optionalText       undefined    undefined    throws
//   definedText        undefined    throws       throws
//   optionalBool       undefined    throws       throws
//   nullableText       throws       null         throws
//   nullableNum        null         null         throws
//   looseText          undefined    undefined    undefined
//   looseNullableText  null         null         null

export type Fields = Record<string, unknown>;

export function isRecord(value: unknown): value is Fields {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

class PayloadError extends Error {}

/** Runs parse and names the payload in the error of a malformed one. */
export function parsePayload<T>(name: string, parse: () => T): T {
  try {
    return parse();
  } catch (error) {
    if (error instanceof PayloadError) throw new Error(`malformed ${name} payload: ${error.message}`);
    throw error;
  }
}

export function fail(path: string, what: string): never {
  throw new PayloadError(`${path} ${what}`);
}

export function object(value: unknown, path: string): Fields {
  return isRecord(value) ? value : fail(path, "is not an object");
}

export function text(o: Fields, key: string, path: string): string {
  const value = o[key];
  return typeof value === "string" ? value : fail(`${path}.${key}`, "is not a string");
}

export function optionalText(o: Fields, key: string, path: string): string | undefined {
  return o[key] === null ? undefined : definedText(o, key, path);
}

export function definedText(o: Fields, key: string, path: string): string | undefined {
  return o[key] === undefined ? undefined : text(o, key, path);
}

export function nullableText(o: Fields, key: string, path: string): string | null {
  const value = o[key];
  if (value === null) return null;
  return typeof value === "string" ? value : fail(`${path}.${key}`, "is not a string or null");
}

export function looseText(o: Fields, key: string): string | undefined {
  const value = o[key];
  return typeof value === "string" ? value : undefined;
}

export function looseNullableText(o: Fields, key: string): string | null {
  return looseText(o, key) ?? null;
}

export function num(o: Fields, key: string, path: string): number {
  const value = o[key];
  return typeof value === "number" && Number.isFinite(value)
    ? value
    : fail(`${path}.${key}`, "is not a number");
}

export function nullableNum(o: Fields, key: string, path: string): number | null {
  return o[key] === null || o[key] === undefined ? null : num(o, key, path);
}

export function bool(o: Fields, key: string, path: string): boolean {
  const value = o[key];
  return typeof value === "boolean" ? value : fail(`${path}.${key}`, "is not a boolean");
}

export function optionalBool(o: Fields, key: string, path: string): boolean | undefined {
  return o[key] === undefined ? undefined : bool(o, key, path);
}

export function list<T>(value: unknown, path: string, parse: (raw: unknown, path: string) => T): T[] {
  if (!Array.isArray(value)) return fail(path, "is not an array");
  return value.map((item, i) => parse(item, `${path}[${i}]`));
}
