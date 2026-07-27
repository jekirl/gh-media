export interface Env {
  MEDIA: R2Bucket;
  API_TOKENS: string;
  PUBLIC_BASE_URL: string;
  MAX_UPLOAD_BYTES?: string;
  UPLOAD_TTL_SECONDS?: string;
  UNREFERENCED_TTL_HOURS?: string;
}

type AssetState = "pending" | "uploaded" | "referenced";

export interface AssetRecord {
  id: string;
  key: string;
  fileName: string;
  contentType: string;
  size: number;
  sha256: string;
  md5: string;
  url: string;
  state: AssetState;
  githubUrl?: string;
  createdAt: string;
  uploadedAt?: string;
  referencedAt?: string;
}

interface UploadRequest {
  fileName: string;
  contentType: string;
  size: number;
  sha256: string;
  md5: string;
}

const MAX_JSON_BYTES = 64 * 1024;
const DEFAULT_MAX_UPLOAD_BYTES = 100 * 1024 * 1024;
const DEFAULT_UPLOAD_TTL_SECONDS = 300;
const DEFAULT_UNREFERENCED_TTL_HOURS = 24;
const RECORD_PREFIX = ".gh-media/assets/";
const UUID_PATTERN = "[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}";

const allowedTypes = new Map<string, Set<string>>([
  ["image/png", new Set([".png"])],
  ["image/jpeg", new Set([".jpg", ".jpeg"])],
  ["image/gif", new Set([".gif"])],
  ["image/webp", new Set([".webp"])],
  ["image/avif", new Set([".avif"])],
  ["video/mp4", new Set([".mp4"])],
  ["video/webm", new Set([".webm"])],
  ["application/pdf", new Set([".pdf"])],
  ["application/zip", new Set([".zip"])],
  ["application/json", new Set([".json"])],
  ["text/plain", new Set([".txt", ".log"])],
  ["text/markdown", new Set([".md"])],
]);

export default {
  fetch: (request, env) => handleRequest(request, env),
  scheduled: (_controller, env, ctx) => {
    ctx.waitUntil(removeStaleUploads(env));
  },
} satisfies ExportedHandler<Env>;

export async function handleRequest(request: Request, env: Env): Promise<Response> {
  try {
    const url = new URL(request.url);
    if (url.pathname === "/healthz" && request.method === "GET") {
      return json({ ok: true });
    }
    if (url.pathname.startsWith("/m/")) {
      return await servePublicAsset(request, env);
    }
    if (!url.pathname.startsWith("/v1/")) {
      return errorResponse(404, "not found");
    }
    if (!(await isAuthorized(request, env.API_TOKENS))) {
      return errorResponse(401, "invalid access token", { "WWW-Authenticate": "Bearer" });
    }

    if (url.pathname === "/v1/status" && request.method === "GET") {
      const configurationError = validateConfiguration(env);
      if (configurationError) return errorResponse(503, configurationError);
      return json({ ok: true });
    }

    if (url.pathname === "/v1/uploads" && request.method === "POST") {
      const configurationError = validateConfiguration(env);
      if (configurationError) return errorResponse(503, configurationError);
      return await authorizeUpload(request, env);
    }

    const contentMatch = url.pathname.match(new RegExp(`^/v1/uploads/(${UUID_PATTERN})/content$`, "i"));
    if (contentMatch?.[1] && request.method === "PUT") {
      return await receiveUpload(contentMatch[1], request, env);
    }

    const completeMatch = url.pathname.match(new RegExp(`^/v1/uploads/(${UUID_PATTERN})/complete$`, "i"));
    if (completeMatch?.[1] && request.method === "POST") {
      return await completeUpload(completeMatch[1], env);
    }

    const referenceMatch = url.pathname.match(new RegExp(`^/v1/assets/(${UUID_PATTERN})/reference$`, "i"));
    if (referenceMatch?.[1] && request.method === "POST") {
      return await referenceAsset(referenceMatch[1], request, env);
    }

    const assetMatch = url.pathname.match(new RegExp(`^/v1/assets/(${UUID_PATTERN})$`, "i"));
    if (assetMatch?.[1]) {
      if (request.method === "GET") {
        return await inspectAsset(assetMatch[1], env);
      }
      if (request.method === "DELETE") {
        return await deleteAsset(assetMatch[1], url.searchParams.get("force") === "true", env);
      }
    }

    return errorResponse(404, "not found");
  } catch (error) {
    console.error("request failed", error);
    return errorResponse(500, "internal error");
  }
}

async function authorizeUpload(request: Request, env: Env): Promise<Response> {
  const input = await readJSON<UploadRequest>(request);
  if (input instanceof Response) return input;
  const validationError = validateUpload(input, env);
  if (validationError) return errorResponse(400, validationError);

  const id = crypto.randomUUID();
  const now = new Date();
  const datePath = `${now.getUTCFullYear()}/${String(now.getUTCMonth() + 1).padStart(2, "0")}`;
  const key = `media/${datePath}/${id}/${input.fileName}`;
  const publicURL = makePublicURL(key, env.PUBLIC_BASE_URL);
  if (!publicURL) return errorResponse(500, "PUBLIC_BASE_URL is invalid");

  const record: AssetRecord = {
    id,
    key,
    fileName: input.fileName,
    contentType: input.contentType,
    size: input.size,
    sha256: input.sha256.toLowerCase(),
    md5: input.md5,
    url: publicURL,
    state: "pending",
    createdAt: now.toISOString(),
  };
  const ttl = boundedInteger(env.UPLOAD_TTL_SECONDS, DEFAULT_UPLOAD_TTL_SECONDS, 30, 3600);
  await writeRecord(env.MEDIA, record);
  return json(
    {
      id,
      uploadUrl: new URL(`/v1/uploads/${id}/content`, request.url).toString(),
      publicUrl: publicURL,
      headers: {
        "Content-Type": record.contentType,
      },
      expiresAt: new Date(now.getTime() + ttl * 1000).toISOString(),
    },
    201,
  );
}

// The upload streams through the Worker into the R2 binding, so the Worker owns the
// object metadata that completeUpload later verifies. R2 rejects the put outright if
// the body does not hash to the MD5 the client committed to at authorization time.
async function receiveUpload(id: string, request: Request, env: Env): Promise<Response> {
  const record = await readRecord(env.MEDIA, id);
  if (!record) return errorResponse(404, "asset not found");
  if (record.state !== "pending") return errorResponse(409, "asset upload is already complete");

  const ttl = boundedInteger(env.UPLOAD_TTL_SECONDS, DEFAULT_UPLOAD_TTL_SECONDS, 30, 3600);
  if (Date.parse(record.createdAt) + ttl * 1000 < Date.now()) {
    return errorResponse(410, "upload authorization has expired");
  }

  const contentType = request.headers.get("Content-Type")?.split(";", 1)[0]?.trim();
  if (contentType !== record.contentType) {
    return errorResponse(415, "Content-Type does not match authorization");
  }
  const declaredLength = request.headers.get("Content-Length");
  if (declaredLength !== null && Number(declaredLength) !== record.size) {
    return errorResponse(413, "Content-Length does not match authorization");
  }
  if (!request.body) return errorResponse(400, "request body is required");

  try {
    await env.MEDIA.put(record.key, request.body, {
      httpMetadata: { contentType: record.contentType },
      customMetadata: { "gh-media-id": record.id, "gh-media-sha256": record.sha256 },
      md5: base64ToArrayBuffer(record.md5),
    });
  } catch (error) {
    console.error("upload failed", error);
    return errorResponse(409, "uploaded body does not match the authorized MD5");
  }

  const stored = await env.MEDIA.head(record.key);
  if (!stored) return errorResponse(500, "upload did not persist");
  if (stored.size !== record.size) {
    await env.MEDIA.delete(record.key);
    return errorResponse(409, "uploaded size does not match authorization");
  }
  return json({ id: record.id, size: stored.size });
}

async function completeUpload(id: string, env: Env): Promise<Response> {
  const record = await readRecord(env.MEDIA, id);
  if (!record) return errorResponse(404, "asset not found");
  if (record.state !== "pending" && record.state !== "uploaded") {
    return errorResponse(409, "asset is already referenced");
  }
  const object = await env.MEDIA.head(record.key);
  if (!object) return errorResponse(409, "R2 upload is not present");
  const actualType = object.httpMetadata?.contentType;
  const actualHash = object.customMetadata?.["gh-media-sha256"];
  const actualID = object.customMetadata?.["gh-media-id"];
  if (object.size !== record.size) return errorResponse(409, "uploaded size does not match authorization");
  if (actualType !== record.contentType) return errorResponse(409, "uploaded Content-Type does not match authorization");
  if (actualHash !== record.sha256 || actualID !== record.id) {
    return errorResponse(409, "uploaded metadata does not match authorization");
  }
  if (object.checksums.md5 && arrayBufferToBase64(object.checksums.md5) !== record.md5) {
    return errorResponse(409, "uploaded MD5 does not match authorization");
  }
  const completed: AssetRecord = {
    ...record,
    state: "uploaded",
    uploadedAt: record.uploadedAt ?? new Date().toISOString(),
  };
  await writeRecord(env.MEDIA, completed);
  return json(publicAsset(completed));
}

async function referenceAsset(id: string, request: Request, env: Env): Promise<Response> {
  const input = await readJSON<{ githubUrl: string }>(request);
  if (input instanceof Response) return input;
  const githubURL = validateGitHubURL(input.githubUrl);
  if (!githubURL) return errorResponse(400, "githubUrl must be an HTTPS URL");
  const record = await readRecord(env.MEDIA, id);
  if (!record) return errorResponse(404, "asset not found");
  if (record.state === "pending") return errorResponse(409, "asset upload is not complete");
  if (record.state === "referenced" && record.githubUrl !== githubURL) {
    return errorResponse(409, "asset is already associated with different GitHub content");
  }
  const referenced: AssetRecord = {
    ...record,
    state: "referenced",
    githubUrl: githubURL,
    referencedAt: record.referencedAt ?? new Date().toISOString(),
  };
  await writeRecord(env.MEDIA, referenced);
  return json(publicAsset(referenced));
}

async function inspectAsset(id: string, env: Env): Promise<Response> {
  const record = await readRecord(env.MEDIA, id);
  if (!record) return errorResponse(404, "asset not found");
  return json(publicAsset(record));
}

async function deleteAsset(id: string, force: boolean, env: Env): Promise<Response> {
  const record = await readRecord(env.MEDIA, id);
  if (!record) return errorResponse(404, "asset not found");
  if (record.state === "referenced" && !force) {
    return errorResponse(409, "asset is referenced on GitHub; pass --force to leave a broken link intentionally");
  }
  await env.MEDIA.delete([record.key, recordKey(id)]);
  return json({ ...publicAsset(record), state: "deleted" });
}

async function servePublicAsset(request: Request, env: Env): Promise<Response> {
  if (request.method !== "GET" && request.method !== "HEAD") {
    return new Response(null, { status: 405, headers: { Allow: "GET, HEAD" } });
  }
  const url = new URL(request.url);
  let parts: string[];
  try {
    parts = url.pathname
      .slice(3)
      .split("/")
      .map((part) => decodeURIComponent(part));
  } catch {
    return errorResponse(400, "invalid media path");
  }
  if (
    parts.length !== 4 ||
    !/^\d{4}$/.test(parts[0] ?? "") ||
    !/^(0[1-9]|1[0-2])$/.test(parts[1] ?? "") ||
    !new RegExp(`^${UUID_PATTERN}$`, "i").test(parts[2] ?? "") ||
    !validFileName(parts[3] ?? "")
  ) {
    return errorResponse(400, "invalid media path");
  }
  const path = parts.join("/");
  const key = `media/${path}`;
  const rangeHeader = request.headers.get("Range");
  let metadata: R2Object | null = null;
  if (request.method === "HEAD" || rangeHeader !== null) {
    metadata = await env.MEDIA.head(key);
    if (!metadata) return errorResponse(404, "not found");
  }
  const range = parseByteRange(rangeHeader, metadata?.size ?? 0);
  if (range === null) {
    if (!metadata) return errorResponse(404, "not found");
    return rangeNotSatisfiable(metadata, key);
  }
  if (request.method === "HEAD") {
    if (!metadata) return errorResponse(404, "not found");
    return assetResponse(null, metadata, key, range);
  }

  const object = await env.MEDIA.get(key, range ? { range } : undefined);
  if (!object || !("body" in object)) return errorResponse(404, "not found");
  return assetResponse(object.body, object, key, range);
}

function assetResponse(
  body: ReadableStream | null,
  object: R2Object,
  key: string,
  range?: R2Range,
): Response {
  const headers = new Headers();
  object.writeHttpMetadata(headers);
  headers.set("ETag", object.httpEtag);
  headers.set("Accept-Ranges", "bytes");
  headers.set("Cache-Control", "public, max-age=31536000, immutable");
  headers.set("Cross-Origin-Resource-Policy", "cross-origin");
  headers.set("X-Content-Type-Options", "nosniff");
  const contentType = object.httpMetadata?.contentType ?? "application/octet-stream";
  const fileName = key.slice(key.lastIndexOf("/") + 1);
  const disposition = contentType.startsWith("image/") || contentType.startsWith("video/") ? "inline" : "attachment";
  headers.set("Content-Disposition", `${disposition}; filename*=UTF-8''${encodeURLComponent(fileName)}`);
  if (range) {
    const { offset, length } = resolvedRange(range, object.size);
    if (offset < 0 || length <= 0 || offset >= object.size || offset + length > object.size) {
      headers.set("Content-Range", `bytes */${object.size}`);
      headers.delete("Content-Length");
      return new Response(null, { status: 416, headers });
    }
    headers.set("Content-Range", `bytes ${offset}-${offset + length - 1}/${object.size}`);
    headers.set("Content-Length", String(length));
    return new Response(body, { status: 206, headers });
  }
  headers.set("Content-Length", String(object.size));
  return new Response(body, { status: 200, headers });
}

function rangeNotSatisfiable(object: R2Object, key: string): Response {
  const headers = new Headers(assetResponse(null, object, key).headers);
  headers.delete("Content-Length");
  headers.set("Content-Range", `bytes */${object.size}`);
  return new Response(null, { status: 416, headers });
}

function parseByteRange(value: string | null, size: number): R2Range | null | undefined {
  if (value === null) return undefined;
  const match = /^bytes=(\d*)-(\d*)$/i.exec(value.trim());
  if (!match) return null;
  const startText = match[1] ?? "";
  const endText = match[2] ?? "";
  if (startText === "") {
    const suffix = parseDecimal(endText);
    if (suffix === null || suffix === 0 || size === 0) return null;
    return { suffix: Math.min(suffix, size) };
  }
  const offset = parseDecimal(startText);
  if (offset === null || offset >= size) return null;
  if (endText === "") return { offset, length: size - offset };
  const requestedEnd = parseDecimal(endText);
  if (requestedEnd === null || requestedEnd < offset) return null;
  const end = Math.min(requestedEnd, size - 1);
  return { offset, length: end - offset + 1 };
}

function parseDecimal(value: string): number | null {
  if (!/^\d+$/.test(value)) return null;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) ? parsed : null;
}

function resolvedRange(range: R2Range, size: number): { offset: number; length: number } {
  if ("suffix" in range) {
    const length = Math.min(range.suffix, size);
    return { offset: size - length, length };
  }
  const offset = range.offset ?? 0;
  return { offset, length: range.length ?? size - offset };
}

export async function removeStaleUploads(env: Env): Promise<void> {
  const ttlHours = boundedInteger(
    env.UNREFERENCED_TTL_HOURS,
    DEFAULT_UNREFERENCED_TTL_HOURS,
    1,
    24 * 30,
  );
  const staleBefore = Date.now() - ttlHours * 60 * 60 * 1000;
  let cursor: string | undefined;
  do {
    const listed = await env.MEDIA.list({ prefix: RECORD_PREFIX, ...(cursor ? { cursor } : {}) });
    for (const object of listed.objects) {
      const id = object.key.slice(RECORD_PREFIX.length, -".json".length);
      const record = await readRecord(env.MEDIA, id);
      if (!record || record.state === "referenced") continue;
      if (Date.parse(record.createdAt) < staleBefore) {
        await env.MEDIA.delete([record.key, recordKey(record.id)]);
      }
    }
    cursor = listed.truncated ? listed.cursor : undefined;
  } while (cursor);
}

function validateUpload(input: UploadRequest, env: Env): string | null {
  if (!input || typeof input !== "object") return "invalid JSON body";
  if (typeof input.fileName !== "string" || !validFileName(input.fileName)) return "invalid fileName";
  if (typeof input.contentType !== "string") return "invalid contentType";
  const extensions = allowedTypes.get(input.contentType);
  const extension = input.fileName.slice(input.fileName.lastIndexOf(".")).toLowerCase();
  if (!extensions?.has(extension)) return "file extension and contentType are not allowed";
  const max = boundedInteger(env.MAX_UPLOAD_BYTES, DEFAULT_MAX_UPLOAD_BYTES, 1, 5 * 1024 * 1024 * 1024);
  if (!Number.isSafeInteger(input.size) || input.size <= 0 || input.size > max) {
    return `size must be between 1 and ${max} bytes`;
  }
  if (typeof input.sha256 !== "string" || !/^[0-9a-f]{64}$/i.test(input.sha256)) return "invalid sha256";
  if (typeof input.md5 !== "string" || !validMD5(input.md5)) return "invalid md5";
  return null;
}

function validateConfiguration(env: Env): string | null {
  if (!env.MEDIA) return "MEDIA bucket binding is not configured";
  const checkKey = "media/2000/01/00000000-0000-4000-8000-000000000000/check.txt";
  if (!makePublicURL(checkKey, env.PUBLIC_BASE_URL)) return "PUBLIC_BASE_URL is invalid";
  return null;
}

function validMD5(value: string): boolean {
  if (!/^[A-Za-z0-9+/]{22}==$/.test(value)) return false;
  try {
    return atob(value).length === 16;
  } catch {
    return false;
  }
}

function base64ToArrayBuffer(value: string): ArrayBuffer {
  const binary = atob(value);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) bytes[index] = binary.charCodeAt(index);
  return bytes.buffer;
}

function arrayBufferToBase64(value: ArrayBuffer): string {
  const bytes = new Uint8Array(value);
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary);
}

function validFileName(value: string): boolean {
  return (
    value.length > 0 &&
    value.length <= 180 &&
    value !== "." &&
    value !== ".." &&
    !value.includes("/") &&
    !value.includes("\\") &&
    !/[\u0000-\u001f\u007f]/.test(value)
  );
}

function validateGitHubURL(value: unknown): string | null {
  if (typeof value !== "string") return null;
  try {
    const url = new URL(value);
    if (url.protocol !== "https:" || url.hostname === "") return null;
    return url.toString();
  } catch {
    return null;
  }
}

function makePublicURL(key: string, base: string): string | null {
  try {
    const url = new URL(base);
    if (url.protocol !== "https:" && !(url.protocol === "http:" && ["localhost", "127.0.0.1"].includes(url.hostname))) {
      return null;
    }
    if (url.username || url.password || (url.pathname !== "/" && url.pathname !== "") || url.search || url.hash) {
      return null;
    }
    const path = key.slice("media/".length).split("/").map(encodeURLComponent).join("/");
    return new URL(`/m/${path}`, url).toString();
  } catch {
    return null;
  }
}

function encodeURLComponent(value: string): string {
  return encodeURIComponent(value).replace(/[!'()*]/g, (character) =>
    `%${character.charCodeAt(0).toString(16).toUpperCase()}`,
  );
}

async function isAuthorized(request: Request, tokenList: string): Promise<boolean> {
  const header = request.headers.get("Authorization") ?? "";
  if (!header.startsWith("Bearer ")) return false;
  const candidate = header.slice("Bearer ".length);
  // API_TOKENS is a secret, so it is absent between the first deploy and `secret put`.
  const tokens = (tokenList ?? "").split(",").map((token) => token.trim()).filter(Boolean);
  if (candidate.length < 32 || tokens.length === 0) return false;
  const candidateHash = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(candidate)));
  for (const token of tokens) {
    const tokenHash = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(token)));
    let difference = candidateHash.length ^ tokenHash.length;
    for (let i = 0; i < candidateHash.length; i += 1) {
      difference |= candidateHash[i]! ^ tokenHash[i]!;
    }
    if (difference === 0) return true;
  }
  return false;
}

async function readJSON<T>(request: Request): Promise<T | Response> {
  const type = request.headers.get("Content-Type")?.split(";", 1)[0]?.trim();
  if (type !== "application/json") return errorResponse(415, "Content-Type must be application/json");
  const length = Number(request.headers.get("Content-Length") ?? 0);
  if (length > MAX_JSON_BYTES) return errorResponse(413, "JSON body is too large");
  const data = await request.arrayBuffer();
  if (data.byteLength > MAX_JSON_BYTES) return errorResponse(413, "JSON body is too large");
  try {
    return JSON.parse(new TextDecoder().decode(data)) as T;
  } catch {
    return errorResponse(400, "invalid JSON body");
  }
}

async function readRecord(bucket: R2Bucket, id: string): Promise<AssetRecord | null> {
  const object = await bucket.get(recordKey(id));
  if (!object || !("body" in object)) return null;
  return object.json<AssetRecord>();
}

async function writeRecord(bucket: R2Bucket, record: AssetRecord): Promise<void> {
  await bucket.put(recordKey(record.id), JSON.stringify(record), {
    httpMetadata: { contentType: "application/json", cacheControl: "no-store" },
  });
}

function recordKey(id: string): string {
  return `${RECORD_PREFIX}${id}.json`;
}

function publicAsset(record: AssetRecord): Omit<AssetRecord, "key"> {
  const { key: _key, ...result } = record;
  return result;
}

function boundedInteger(value: string | undefined, fallback: number, min: number, max: number): number {
  if (!value) return fallback;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) && parsed >= min && parsed <= max ? parsed : fallback;
}

function json(value: unknown, status = 200): Response {
  return Response.json(value, {
    status,
    headers: {
      "Cache-Control": "no-store",
      "X-Content-Type-Options": "nosniff",
    },
  });
}

function errorResponse(status: number, message: string, headers?: HeadersInit): Response {
  const response = json({ error: message }, status);
  if (headers) {
    for (const [name, value] of new Headers(headers)) response.headers.set(name, value);
  }
  return response;
}
