import { describe, expect, it } from "vitest";
import { handleRequest, type AssetRecord, type Env } from "./index";

const TOKEN = "test-token-that-is-at-least-32-characters";

interface StoredObject {
  body: Uint8Array;
  httpMetadata: R2HTTPMetadata;
  customMetadata: Record<string, string>;
  md5?: Uint8Array;
}

class MemoryBucket {
  readonly objects = new Map<string, StoredObject>();
  failPuts = false;
  // R2 verifies the md5 put option against the body it received and fails the put on a
  // mismatch. This substitute cannot hash, so it simulates that rejection on demand.
  rejectChecksum = false;

  async put(
    key: string,
    value: string | ArrayBuffer | ArrayBufferView | ReadableStream | Blob | null,
    options?: R2PutOptions,
  ): Promise<R2Object> {
    if (this.failPuts) throw new Error("R2 unavailable");
    if (this.rejectChecksum && options?.md5) {
      throw new Error("put: The Content-MD5 you specified did not match what we received.");
    }
    let body: Uint8Array;
    if (typeof value === "string") body = new TextEncoder().encode(value);
    else if (value instanceof ArrayBuffer) body = new Uint8Array(value);
    else if (ArrayBuffer.isView(value)) body = new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
    else if (value instanceof Blob) body = new Uint8Array(await value.arrayBuffer());
    else if (value instanceof ReadableStream) body = new Uint8Array(await new Response(value).arrayBuffer());
    else body = new Uint8Array();
    const stored: StoredObject = {
      body,
      httpMetadata: options?.httpMetadata instanceof Headers ? {} : (options?.httpMetadata ?? {}),
      customMetadata: options?.customMetadata ?? {},
      ...(options?.md5 ? { md5: toBytes(options.md5) } : {}),
    };
    this.objects.set(key, stored);
    return this.asObject(key, stored);
  }

  async get(key: string, options?: R2GetOptions): Promise<R2ObjectBody | R2Object | null> {
    const stored = this.objects.get(key);
    if (!stored) return null;
    let body = stored.body;
    let range: R2Range | undefined;
    if (options?.range && !(options.range instanceof Headers)) {
      range = options.range;
      if ("suffix" in range) {
        body = stored.body.slice(stored.body.length - range.suffix);
      } else {
        const offset = range.offset ?? 0;
        body = stored.body.slice(offset, offset + (range.length ?? stored.body.length - offset));
      }
    }
    const object = this.asObject(key, stored, range);
    return {
      ...object,
      body: new Blob([body]).stream(),
      bodyUsed: false,
      arrayBuffer: async () => body.buffer.slice(body.byteOffset, body.byteOffset + body.byteLength),
      text: async () => new TextDecoder().decode(body),
      json: async <T>() => JSON.parse(new TextDecoder().decode(body)) as T,
      blob: async () => new Blob([body]),
    } as R2ObjectBody;
  }

  async head(key: string): Promise<R2Object | null> {
    const stored = this.objects.get(key);
    return stored ? this.asObject(key, stored) : null;
  }

  async delete(keys: string | string[]): Promise<void> {
    for (const key of Array.isArray(keys) ? keys : [keys]) this.objects.delete(key);
  }

  async list(options?: R2ListOptions): Promise<R2Objects> {
    const objects = [...this.objects.entries()]
      .filter(([key]) => !options?.prefix || key.startsWith(options.prefix))
      .map(([key, stored]) => this.asObject(key, stored));
    return { objects, truncated: false, delimitedPrefixes: [] } as R2Objects;
  }

  seed(key: string, body: Uint8Array, contentType: string, customMetadata: Record<string, string>): void {
    this.objects.set(key, { body, httpMetadata: { contentType }, customMetadata });
  }

  async record(id: string): Promise<AssetRecord> {
    const stored = this.objects.get(`.gh-media/assets/${id}.json`);
    if (!stored) throw new Error("missing record");
    return JSON.parse(new TextDecoder().decode(stored.body)) as AssetRecord;
  }

  private asObject(key: string, stored: StoredObject, range?: R2Range): R2Object {
    const object = {
      key,
      version: "1",
      size: stored.body.length,
      etag: "test-etag",
      httpEtag: '"test-etag"',
      uploaded: new Date(),
      httpMetadata: stored.httpMetadata,
      customMetadata: stored.customMetadata,
      range,
      checksums: stored.md5 ? { md5: stored.md5.slice().buffer } : {},
      storageClass: "Standard",
      writeHttpMetadata(headers: Headers) {
        if (stored.httpMetadata.contentType) headers.set("Content-Type", stored.httpMetadata.contentType);
        if (stored.httpMetadata.cacheControl) headers.set("Cache-Control", stored.httpMetadata.cacheControl);
      },
    };
    return object as unknown as R2Object;
  }
}

function toBytes(value: ArrayBuffer | ArrayBufferView | string): Uint8Array {
  if (typeof value === "string") {
    return Uint8Array.from(value.match(/../g) ?? [], (pair) => Number.parseInt(pair, 16));
  }
  if (ArrayBuffer.isView(value)) {
    return new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
  }
  return new Uint8Array(value);
}

function makeEnv(bucket: MemoryBucket): Env {
  return {
    MEDIA: bucket as unknown as R2Bucket,
    API_TOKENS: TOKEN,
    PUBLIC_BASE_URL: "https://media.example.com",
  };
}

async function authorize(env: Env): Promise<{ id: string }> {
  const response = await handleRequest(
    apiRequest("/v1/uploads", {
      method: "POST",
      body: JSON.stringify({
        fileName: "screen.png",
        contentType: "image/png",
        size: 12,
        sha256: "a".repeat(64),
        md5: "AAAAAAAAAAAAAAAAAAAAAA==",
      }),
    }),
    env,
  );
  if (response.status !== 201) throw new Error(`authorization failed: ${response.status}`);
  return response.json<{ id: string }>();
}

function uploadRequest(path: string, body: Uint8Array, contentType = "image/png"): Request {
  return new Request(`https://media.example.com${path}`, {
    method: "PUT",
    body,
    headers: { Authorization: `Bearer ${TOKEN}`, "Content-Type": contentType },
  });
}

function apiRequest(path: string, init: RequestInit = {}): Request {
  const headers = new Headers(init.headers);
  headers.set("Authorization", `Bearer ${TOKEN}`);
  if (init.body) headers.set("Content-Type", "application/json");
  return new Request(`https://media.example.com${path}`, { ...init, headers });
}

describe("gh-media Worker", () => {
  it("requires a token for management routes", async () => {
    const response = await handleRequest(
      new Request("https://media.example.com/v1/assets/anything"),
      makeEnv(new MemoryBucket()),
    );
    expect(response.status).toBe(401);

    const status = await handleRequest(apiRequest("/v1/status"), makeEnv(new MemoryBucket()));
    expect(status.status).toBe(200);
  });

  it("authorizes, completes, serves, references, and deletes an upload", async () => {
    const bucket = new MemoryBucket();
    const env = makeEnv(bucket);
    const authorization = await handleRequest(
      apiRequest("/v1/uploads", {
        method: "POST",
        body: JSON.stringify({
          fileName: "screen.png",
          contentType: "image/png",
          size: 12,
          sha256: "a".repeat(64),
          md5: "AAAAAAAAAAAAAAAAAAAAAA==",
        }),
      }),
      env,
    );
    expect(authorization.status).toBe(201);
    const upload = await authorization.json<{
      id: string;
      uploadUrl: string;
      publicUrl: string;
    }>();
    expect(upload.uploadUrl).toBe(`https://media.example.com/v1/uploads/${upload.id}/content`);
    expect(upload.publicUrl).toMatch(/^https:\/\/media\.example\.com\/m\//);

    const encodedAuthorization = await handleRequest(
      apiRequest("/v1/uploads", {
        method: "POST",
        body: JSON.stringify({
          fileName: "screen (1)!.png",
          contentType: "image/png",
          size: 12,
          sha256: "b".repeat(64),
          md5: "AAAAAAAAAAAAAAAAAAAAAA==",
        }),
      }),
      env,
    );
    expect(encodedAuthorization.status).toBe(201);
    const encodedUpload = await encodedAuthorization.json<{ uploadUrl: string; publicUrl: string }>();
    expect(new URL(encodedUpload.publicUrl).pathname).toContain("screen%20%281%29%21.png");

    const pending = await bucket.record(upload.id);
    expect(pending.state).toBe("pending");

    const content = Uint8Array.from({ length: 12 }, (_, index) => index);
    const sent = await handleRequest(uploadRequest(`/v1/uploads/${upload.id}/content`, content), env);
    expect(sent.status).toBe(200);
    expect(bucket.objects.get(pending.key)?.customMetadata).toEqual({
      "gh-media-id": upload.id,
      "gh-media-sha256": "a".repeat(64),
    });

    const completed = await handleRequest(
      apiRequest(`/v1/uploads/${upload.id}/complete`, { method: "POST" }),
      env,
    );
    expect(completed.status).toBe(200);
    expect((await bucket.record(upload.id)).state).toBe("uploaded");

    const publicHead = await handleRequest(new Request(upload.publicUrl, { method: "HEAD" }), env);
    expect(publicHead.status).toBe(200);
    expect(publicHead.headers.get("Content-Type")).toBe("image/png");
    expect(publicHead.headers.get("Cache-Control")).toContain("immutable");

    const suffix = await handleRequest(
      new Request(upload.publicUrl, { headers: { Range: "bytes=-4" } }),
      env,
    );
    expect(suffix.status).toBe(206);
    expect(suffix.headers.get("Content-Range")).toBe("bytes 8-11/12");
    expect(suffix.headers.get("Content-Length")).toBe("4");
    expect([...new Uint8Array(await suffix.arrayBuffer())]).toEqual([8, 9, 10, 11]);

    const suffixHead = await handleRequest(
      new Request(upload.publicUrl, { method: "HEAD", headers: { Range: "bytes=-4" } }),
      env,
    );
    expect(suffixHead.status).toBe(206);
    expect(suffixHead.headers.get("Content-Range")).toBe("bytes 8-11/12");

    const emptySuffix = await handleRequest(
      new Request(upload.publicUrl, { headers: { Range: "bytes=-0" } }),
      env,
    );
    expect(emptySuffix.status).toBe(416);
    expect(emptySuffix.headers.get("Content-Range")).toBe("bytes */12");

    const beyondEnd = await handleRequest(
      new Request(upload.publicUrl, { headers: { Range: "bytes=12-" } }),
      env,
    );
    expect(beyondEnd.status).toBe(416);
    expect(beyondEnd.headers.get("Content-Range")).toBe("bytes */12");

    const referenced = await handleRequest(
      apiRequest(`/v1/assets/${upload.id}/reference`, {
        method: "POST",
        body: JSON.stringify({ githubUrl: "https://github.com/owner/repo/issues/9#issuecomment-1" }),
      }),
      env,
    );
    expect(referenced.status).toBe(200);
    expect((await bucket.record(upload.id)).state).toBe("referenced");

    const refusedDelete = await handleRequest(
      apiRequest(`/v1/assets/${upload.id}`, { method: "DELETE" }),
      env,
    );
    expect(refusedDelete.status).toBe(409);
    const deleted = await handleRequest(
      apiRequest(`/v1/assets/${upload.id}?force=true`, { method: "DELETE" }),
      env,
    );
    expect(deleted.status).toBe(200);
    expect(bucket.objects.has(pending.key)).toBe(false);
  });

  it("rejects active-content and mismatched file types", async () => {
    const response = await handleRequest(
      apiRequest("/v1/uploads", {
        method: "POST",
        body: JSON.stringify({
          fileName: "payload.svg",
          contentType: "image/svg+xml",
          size: 100,
          sha256: "b".repeat(64),
          md5: "AAAAAAAAAAAAAAAAAAAAAA==",
        }),
      }),
      makeEnv(new MemoryBucket()),
    );
    expect(response.status).toBe(400);
  });

  it("reports incomplete upload configuration", async () => {
    const bucket = new MemoryBucket();
    const env = makeEnv(bucket);
    env.PUBLIC_BASE_URL = "http://media.example.com";
    const status = await handleRequest(apiRequest("/v1/status"), env);
    expect(status.status).toBe(503);
    expect(await status.json()).toEqual({ error: "PUBLIC_BASE_URL is invalid" });

    const upload = await handleRequest(
      apiRequest("/v1/uploads", {
        method: "POST",
        body: JSON.stringify({
          fileName: "screen.png",
          contentType: "image/png",
          size: 12,
          sha256: "a".repeat(64),
          md5: "AAAAAAAAAAAAAAAAAAAAAA==",
        }),
      }),
      env,
    );
    expect(upload.status).toBe(503);
    expect(bucket.objects.size).toBe(0);
  });

  it("rejects a content upload that does not match its authorization", async () => {
    const bucket = new MemoryBucket();
    const env = makeEnv(bucket);
    const { id } = await authorize(env);
    const record = await bucket.record(id);
    const content = Uint8Array.from({ length: 12 }, (_, index) => index);

    const anonymous = await handleRequest(
      new Request(`https://media.example.com/v1/uploads/${id}/content`, {
        method: "PUT",
        body: content,
        headers: { "Content-Type": "image/png" },
      }),
      env,
    );
    expect(anonymous.status).toBe(401);

    const wrongType = await handleRequest(
      uploadRequest(`/v1/uploads/${id}/content`, content, "image/jpeg"),
      env,
    );
    expect(wrongType.status).toBe(415);

    const wrongSize = await handleRequest(
      uploadRequest(`/v1/uploads/${id}/content`, content.slice(0, 8)),
      env,
    );
    expect(wrongSize.status).toBeGreaterThanOrEqual(400);
    expect(bucket.objects.has(record.key)).toBe(false);

    bucket.rejectChecksum = true;
    const corrupted = await handleRequest(uploadRequest(`/v1/uploads/${id}/content`, content), env);
    expect(corrupted.status).toBe(409);
    expect(await corrupted.json()).toEqual({
      error: "uploaded body does not match the authorized MD5",
    });
    bucket.rejectChecksum = false;

    expect(bucket.objects.has(record.key)).toBe(false);
  });

  it("rejects a content upload after the authorization expires", async () => {
    const bucket = new MemoryBucket();
    const env = makeEnv(bucket);
    const { id } = await authorize(env);
    const record = await bucket.record(id);
    bucket.objects.set(`.gh-media/assets/${id}.json`, {
      body: new TextEncoder().encode(
        JSON.stringify({ ...record, createdAt: new Date(Date.now() - 3_600_000).toISOString() }),
      ),
      httpMetadata: { contentType: "application/json" },
      customMetadata: {},
    });

    const late = await handleRequest(
      uploadRequest(`/v1/uploads/${id}/content`, Uint8Array.from({ length: 12 }, (_, i) => i)),
      env,
    );
    expect(late.status).toBe(410);
    expect(bucket.objects.has(record.key)).toBe(false);
  });

  it("turns storage exceptions into a clean API error", async () => {
    const bucket = new MemoryBucket();
    bucket.failPuts = true;
    const response = await handleRequest(
      apiRequest("/v1/uploads", {
        method: "POST",
        body: JSON.stringify({
          fileName: "screen.png",
          contentType: "image/png",
          size: 12,
          sha256: "a".repeat(64),
          md5: "AAAAAAAAAAAAAAAAAAAAAA==",
        }),
      }),
      makeEnv(bucket),
    );
    expect(response.status).toBe(500);
    expect(await response.json()).toEqual({ error: "internal error" });
  });
});
