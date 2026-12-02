import { describe, expect, test } from "bun:test";
import {
  GPG_KEY_ID,
  USER_AGENT,
  buildVersionsPayload,
  compareSemverDesc,
  handleRequest,
  matchRoute,
  parseGitTagRefs,
  parseManifestProtocols,
  parseNextLink,
  parsePlatformsFromAssets,
  parseSha256Sums,
  type CacheLike,
  type Fetcher,
  type GitHubRelease,
  type RegistryDeps,
} from "./registry";

const realGpgKey = await Bun.file(
  new URL("../../keys/release-signing.asc", import.meta.url),
).text();

class MemoryCache implements CacheLike {
  readonly store = new Map<string, Response>();

  async match(request: Request): Promise<Response | undefined> {
    const found = this.store.get(request.url);
    return found ? found.clone() : undefined;
  }

  async put(request: Request, response: Response): Promise<void> {
    this.store.set(request.url, response.clone());
  }
}

function makeDeps(
  fetcher: Fetcher,
  cache: CacheLike | null = new MemoryCache(),
): { deps: RegistryDeps; pending: Promise<unknown>[] } {
  const pending: Promise<unknown>[] = [];
  return {
    pending,
    deps: {
      fetcher,
      cache,
      waitUntil: (p) => {
        pending.push(p);
      },
      gpgPublicKey: realGpgKey,
    },
  };
}

const SAMPLE_SHA256SUMS = [
  "530df54e214a1a2a0f69073d1e9c414aff43d9c1497635e49e098a87d61d9f20  terraform-provider-ezghcloud_0.15.0_darwin_amd64.zip",
  "02001748caebac678e8f8679a873050ceb22f9280241b1d7a114d381b00b65f7  terraform-provider-ezghcloud_0.15.0_darwin_arm64.zip",
  "997ba18d847fa56c1dc5a37154c39b9fa0bf0890c27d9f9c148efa18a48429cd  terraform-provider-ezghcloud_0.15.0_linux_amd64.zip",
  "4c970f2804132aa2ab877d509b3e471ef736f6a01022d1cc8841f3c5bf218398  terraform-provider-ezghcloud_0.15.0_linux_arm64.zip",
  "d5187e137820fd4f0d0bafc79096900d38d7f8fbbdee1f306f9f1a4fa16e95fc  terraform-provider-ezghcloud_0.15.0_windows_amd64.zip",
  "612240f2d62158d40d6733896fe98f8300d46333f347759d050b10e139c8e027  terraform-provider-ezghcloud_0.15.0_windows_arm64.zip",
  "f809ab383cca0a5f83072981c64208cbd7fa67e986a86ee02dd2c82333221e32  terraform-provider-ezghcloud_0.15.0_manifest.json",
].join("\n");

describe("route matching", () => {
  test("matches discovery, health, versions, and download routes", () => {
    expect(matchRoute("/.well-known/terraform.json")).toEqual({
      kind: "discovery",
    });
    expect(matchRoute("/health")).toEqual({ kind: "health" });
    expect(matchRoute("/v1/providers/ezgamehost/ezghcloud/versions")).toEqual({
      kind: "versions",
      namespace: "ezgamehost",
      type: "ezghcloud",
    });
    expect(
      matchRoute(
        "/v1/providers/ezgamehost/ezghcloud/0.15.0/download/linux/amd64",
      ),
    ).toEqual({
      kind: "download",
      namespace: "ezgamehost",
      type: "ezghcloud",
      version: "0.15.0",
      os: "linux",
      arch: "amd64",
    });
  });

  test("returns null for unknown paths", () => {
    expect(matchRoute("/")).toBeNull();
    expect(matchRoute("/v1/providers/ezgamehost/ezghcloud")).toBeNull();
    expect(
      matchRoute("/v1/providers/ezgamehost/ezghcloud/0.15.0/download/linux"),
    ).toBeNull();
    expect(
      matchRoute(
        "/v1/providers/ezgamehost/ezghcloud/0.15.0/download/linux/amd64/extra",
      ),
    ).toBeNull();
  });
});

describe("parsers", () => {
  test("parsePlatformsFromAssets extracts and sorts platforms for matching version", () => {
    const platforms = parsePlatformsFromAssets("0.15.0", [
      { name: "terraform-provider-ezghcloud_0.15.0_windows_arm64.zip" },
      { name: "terraform-provider-ezghcloud_0.15.0_linux_amd64.zip" },
      { name: "terraform-provider-ezghcloud_0.15.0_darwin_arm64.zip" },
      { name: "terraform-provider-ezghcloud_0.15.0_darwin_amd64.zip" },
      { name: "terraform-provider-ezghcloud_0.15.0_SHA256SUMS" },
      { name: "terraform-provider-ezghcloud_0.15.0_manifest.json" },
      { name: "terraform-provider-ezghcloud_0.14.0_linux_amd64.zip" },
    ]);

    expect(platforms).toEqual([
      { os: "darwin", arch: "amd64" },
      { os: "darwin", arch: "arm64" },
      { os: "linux", arch: "amd64" },
      { os: "windows", arch: "arm64" },
    ]);
  });

  test("parseManifestProtocols parses valid protocol_versions and rejects invalid ones", () => {
    expect(
      parseManifestProtocols(
        JSON.stringify({ version: 1, metadata: { protocol_versions: ["6.0"] } }),
      ),
    ).toEqual(["6.0"]);
    expect(
      parseManifestProtocols(
        JSON.stringify({
          version: 1,
          metadata: { protocol_versions: ["5.0", "6.0"] },
        }),
      ),
    ).toEqual(["5.0", "6.0"]);
    expect(parseManifestProtocols("not json")).toBeNull();
    expect(parseManifestProtocols(JSON.stringify({ metadata: {} }))).toBeNull();
  });

  test("parseSha256Sums handles standard, binary-marker, uppercase, and CRLF formats", () => {
    const text = [
      "997BA18D847FA56C1DC5A37154C39B9FA0BF0890C27D9F9C148EFA18A48429CD  terraform-provider-ezghcloud_0.15.0_linux_amd64.zip",
      "02001748caebac678e8f8679a873050ceb22f9280241b1d7a114d381b00b65f7 *terraform-provider-ezghcloud_0.15.0_darwin_arm64.zip",
      "",
      "not-a-valid-line",
    ].join("\r\n");

    const sums = parseSha256Sums(text);
    expect(sums.size).toBe(2);
    expect(sums.get("terraform-provider-ezghcloud_0.15.0_linux_amd64.zip")).toBe(
      "997ba18d847fa56c1dc5a37154c39b9fa0bf0890c27d9f9c148efa18a48429cd",
    );
    expect(
      sums.get("terraform-provider-ezghcloud_0.15.0_darwin_arm64.zip"),
    ).toBe(
      "02001748caebac678e8f8679a873050ceb22f9280241b1d7a114d381b00b65f7",
    );
  });

  test("parseNextLink extracts next GitHub API page only", () => {
    expect(
      parseNextLink(
        '<https://api.github.com/repositories/1/releases?page=2>; rel="next", <https://api.github.com/repositories/1/releases?page=3>; rel="last"',
      ),
    ).toBe("https://api.github.com/repositories/1/releases?page=2");
    expect(
      parseNextLink(
        '<https://evil.example.com/releases?page=2>; rel="next"',
      ),
    ).toBeNull();
    expect(parseNextLink(null)).toBeNull();
  });

  test("buildVersionsPayload excludes drafts and reads manifest protocols", async () => {
    const releases: GitHubRelease[] = [
      {
        tag_name: "v0.16.0",
        draft: true,
        assets: [
          { name: "terraform-provider-ezghcloud_0.16.0_linux_amd64.zip" },
        ],
      },
      {
        tag_name: "v0.15.0",
        draft: false,
        assets: [
          { name: "terraform-provider-ezghcloud_0.15.0_linux_amd64.zip" },
          { name: "terraform-provider-ezghcloud_0.15.0_darwin_arm64.zip" },
          {
            name: "terraform-provider-ezghcloud_0.15.0_manifest.json",
            browser_download_url:
              "https://github.com/ezgamehost/terraform-provider-ezghcloud/releases/download/v0.15.0/terraform-provider-ezghcloud_0.15.0_manifest.json",
          },
        ],
      },
      {
        tag_name: "v0.14.0",
        draft: false,
        assets: [
          { name: "terraform-provider-ezghcloud_0.14.0_linux_amd64.zip" },
        ],
      },
      {
        tag_name: "not-semver",
        draft: false,
        assets: [],
      },
    ];

    const fetcher = (async (input: string | URL | Request) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.endsWith("0.15.0_manifest.json")) {
        return new Response(
          JSON.stringify({
            version: 1,
            metadata: { protocol_versions: ["6.0"] },
          }),
          { status: 200 },
        );
      }
      return new Response("not found", { status: 404 });
    }) as typeof fetch;

    const payload = await buildVersionsPayload(releases, fetcher);
    expect(payload).toEqual({
      versions: [
        {
          version: "0.15.0",
          protocols: ["6.0"],
          platforms: [
            { os: "darwin", arch: "arm64" },
            { os: "linux", arch: "amd64" },
          ],
        },
        {
          version: "0.14.0",
          protocols: ["6.0"],
          platforms: [{ os: "linux", arch: "amd64" }],
        },
      ],
    });
  });
});

describe("HTTP handler", () => {
  test("GET /.well-known/terraform.json returns providers.v1", async () => {
    const { deps } = makeDeps(fetch);
    const res = await handleRequest(
      new Request("https://tf.ezghcloud.com/.well-known/terraform.json"),
      deps,
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ "providers.v1": "/v1/providers/" });
  });

  test("HEAD /.well-known/terraform.json returns 200 with empty body", async () => {
    const { deps } = makeDeps(fetch);
    const res = await handleRequest(
      new Request("https://tf.ezghcloud.com/.well-known/terraform.json", {
        method: "HEAD",
      }),
      deps,
    );
    expect(res.status).toBe(200);
    expect(await res.text()).toBe("");
  });

  test("GET /v1/providers/ezgamehost/ezghcloud/versions lists releases and caches response", async () => {
    let apiCalls = 0;
    const seenUserAgents: string[] = [];
    const fetcher = (async (
      input: string | URL | Request,
      init?: RequestInit,
    ) => {
      const url = typeof input === "string" ? input : input.toString();
      const ua = new Headers(init?.headers).get("user-agent") ?? "";
      seenUserAgents.push(ua);

      if (url.startsWith("https://api.github.com/")) {
        apiCalls++;
        return new Response(
          JSON.stringify([
            {
              tag_name: "v0.15.0",
              draft: false,
              assets: [
                { name: "terraform-provider-ezghcloud_0.15.0_linux_amd64.zip" },
                { name: "terraform-provider-ezghcloud_0.15.0_darwin_arm64.zip" },
              ],
            },
          ]),
          { status: 200 },
        );
      }
      return new Response("not found", { status: 404 });
    }) as typeof fetch;

    const { deps, pending } = makeDeps(fetcher);

    const res1 = await handleRequest(
      new Request(
        "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/versions",
      ),
      deps,
    );
    await Promise.all(pending);
    expect(res1.status).toBe(200);
    expect(res1.headers.get("cache-control")).toBe("public, max-age=300");
    expect(await res1.json()).toEqual({
      versions: [
        {
          version: "0.15.0",
          protocols: ["6.0"],
          platforms: [
            { os: "darwin", arch: "arm64" },
            { os: "linux", arch: "amd64" },
          ],
        },
      ],
    });
    expect(apiCalls).toBe(1);
    expect(seenUserAgents[0]).toBe(USER_AGENT);

    // Second request (even with query params) hits cache without calling GitHub.
    const res2 = await handleRequest(
      new Request(
        "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/versions?cachebust=1",
      ),
      deps,
    );
    expect(res2.status).toBe(200);
    expect(apiCalls).toBe(1);
  });

  test("GET download endpoint returns spec-compliant payload with real GPG key and caches 24h", async () => {
    let shasumFetches = 0;
    const fetcher = (async (input: string | URL | Request) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.endsWith("_SHA256SUMS")) {
        shasumFetches++;
        return new Response(SAMPLE_SHA256SUMS, { status: 200 });
      }
      if (url.endsWith("_manifest.json")) {
        return new Response(
          JSON.stringify({ version: 1, metadata: { protocol_versions: ["6.0"] } }),
          { status: 200 },
        );
      }
      return new Response("not found", { status: 404 });
    }) as typeof fetch;

    const { deps, pending } = makeDeps(fetcher);
    const reqUrl =
      "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/0.15.0/download/linux/amd64";

    const res1 = await handleRequest(new Request(reqUrl), deps);
    await Promise.all(pending);
    expect(res1.status).toBe(200);
    expect(res1.headers.get("cache-control")).toBe("public, max-age=86400");

    const body = (await res1.json()) as Record<string, unknown>;
    expect(body).toEqual({
      protocols: ["6.0"],
      os: "linux",
      arch: "amd64",
      filename: "terraform-provider-ezghcloud_0.15.0_linux_amd64.zip",
      download_url:
        "https://github.com/ezgamehost/terraform-provider-ezghcloud/releases/download/v0.15.0/terraform-provider-ezghcloud_0.15.0_linux_amd64.zip",
      shasums_url:
        "https://github.com/ezgamehost/terraform-provider-ezghcloud/releases/download/v0.15.0/terraform-provider-ezghcloud_0.15.0_SHA256SUMS",
      shasums_signature_url:
        "https://github.com/ezgamehost/terraform-provider-ezghcloud/releases/download/v0.15.0/terraform-provider-ezghcloud_0.15.0_SHA256SUMS.sig",
      shasum:
        "997ba18d847fa56c1dc5a37154c39b9fa0bf0890c27d9f9c148efa18a48429cd",
      signing_keys: {
        gpg_public_keys: [
          {
            key_id: GPG_KEY_ID,
            ascii_armor: realGpgKey.replace(/\r\n/g, "\n").trim() + "\n",
            source: "EZGH Cloud",
            source_url:
              "https://github.com/ezgamehost/terraform-provider-ezghcloud/blob/main/keys/release-signing.asc",
          },
        ],
      },
    });
    expect(shasumFetches).toBe(1);

    // Cached on 2nd request
    const res2 = await handleRequest(new Request(reqUrl), deps);
    expect(res2.status).toBe(200);
    expect(shasumFetches).toBe(1);
  });

  test("returns 404 JSON for unknown namespace/type, missing version, missing platform, and unknown routes", async () => {
    const fetcher = (async (input: string | URL | Request) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("v0.15.0") && url.endsWith("_SHA256SUMS")) {
        return new Response(SAMPLE_SHA256SUMS, { status: 200 });
      }
      return new Response("not found", { status: 404 });
    }) as typeof fetch;

    const { deps } = makeDeps(fetcher);

    const cases = [
      "https://tf.ezghcloud.com/v1/providers/other/ezghcloud/versions",
      "https://tf.ezghcloud.com/v1/providers/ezgamehost/other/versions",
      "https://tf.ezghcloud.com/v1/providers/other/ezghcloud/0.15.0/download/linux/amd64",
      "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/9.9.9/download/linux/amd64",
      "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/0.15.0/download/freebsd/amd64",
      "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/..%2Fevil/download/linux/amd64",
      "https://tf.ezghcloud.com/unknown/path",
    ];

    for (const url of cases) {
      const res = await handleRequest(new Request(url), deps);
      expect(res.status).toBe(404);
      const body = (await res.json()) as { errors?: unknown };
      expect(Array.isArray(body.errors)).toBe(true);
    }
  });

  test("returns 405 JSON for non-GET/HEAD methods", async () => {
    const { deps } = makeDeps(fetch);
    const res = await handleRequest(
      new Request("https://tf.ezghcloud.com/.well-known/terraform.json", {
        method: "POST",
      }),
      deps,
    );
    expect(res.status).toBe(405);
    expect(res.headers.get("allow")).toBe("GET, HEAD");
  });

  test("follows GitHub API pagination across multiple pages", async () => {
    const requestedUrls: string[] = [];
    const fetcher = (async (input: string | URL | Request) => {
      const url = typeof input === "string" ? input : input.toString();
      requestedUrls.push(url);
      if (url.includes("page=2")) {
        return new Response(
          JSON.stringify([
            {
              tag_name: "v0.1.0",
              draft: false,
              assets: [
                { name: "terraform-provider-ezghcloud_0.1.0_linux_amd64.zip" },
              ],
            },
          ]),
          { status: 200 },
        );
      }
      return new Response(
        JSON.stringify([
          {
            tag_name: "v0.2.0",
            draft: false,
            assets: [
              { name: "terraform-provider-ezghcloud_0.2.0_linux_amd64.zip" },
            ],
          },
        ]),
        {
          status: 200,
          headers: {
            link: '<https://api.github.com/repos/ezgamehost/terraform-provider-ezghcloud/releases?per_page=100&page=2>; rel="next"',
          },
        },
      );
    }) as typeof fetch;

    const { deps } = makeDeps(fetcher);
    const res = await handleRequest(
      new Request(
        "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/versions",
      ),
      deps,
    );
    expect(res.status).toBe(200);
    const body = (await res.json()) as { versions: Array<{ version: string }> };
    expect(body.versions.map((v) => v.version)).toEqual(["0.2.0", "0.1.0"]);
    expect(requestedUrls.length).toBe(2);
  });

  test("does not cache upstream GitHub errors", async () => {
    let calls = 0;
    const fetcher: Fetcher = async () => {
      calls++;
      if (calls === 1) {
        return new Response("upstream error", { status: 500 });
      }
      return new Response(
        JSON.stringify([
          {
            tag_name: "v0.15.0",
            draft: false,
            assets: [
              { name: "terraform-provider-ezghcloud_0.15.0_linux_amd64.zip" },
            ],
          },
        ]),
        { status: 200 },
      );
    };

    const cache = new MemoryCache();
    const { deps, pending } = makeDeps(fetcher, cache);
    const url =
      "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/versions";

    const errRes = await handleRequest(new Request(url), deps);
    await Promise.all(pending);
    expect(errRes.status).toBe(502);
    expect(cache.store.size).toBe(0);

    const okRes = await handleRequest(new Request(url), deps);
    await Promise.all(pending);
    expect(okRes.status).toBe(200);
    expect(cache.store.size).toBe(1);
    expect(calls).toBe(2);
  });

  test("parseGitTagRefs extracts and sorts semver tags descending", () => {
    const sample = [
      "001e# service=git-upload-pack",
      "00001111111111111111111111111111111111111111 refs/heads/main",
      "003f2222222222222222222222222222222222222222 refs/tags/v0.7.0",
      "003f3333333333333333333333333333333333333333 refs/tags/v0.7.1",
      "003f4444444444444444444444444444444444444444 refs/tags/v0.7.1^{}",
      "003f5555555555555555555555555555555555555555 refs/tags/v0.15.0",
      "003f6666666666666666666666666666666666666666 refs/tags/v0.15.0-rc.1",
      "003f7777777777777777777777777777777777777777 refs/tags/not-a-version",
    ].join("\n");

    expect(parseGitTagRefs(sample)).toEqual([
      "0.15.0",
      "0.15.0-rc.1",
      "0.7.1",
      "0.7.0",
    ]);
    expect(compareSemverDesc("0.15.0", "0.7.1")).toBeLessThan(0);
  });

  test("falls back to github.com git refs + SHA256SUMS when api.github.com returns 403", async () => {
    const fetcher: Fetcher = async (input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.startsWith("https://api.github.com/")) {
        return new Response("rate limit exceeded", { status: 403 });
      }
      if (url.includes("/info/refs?service=git-upload-pack")) {
        return new Response(
          [
            "003f1111 refs/tags/v0.16.0", // draft / no release yet -> 404 on SHA256SUMS
            "003f2222 refs/tags/v0.15.0",
          ].join("\n"),
          { status: 200 },
        );
      }
      if (url.endsWith("0.15.0_SHA256SUMS")) {
        return new Response(SAMPLE_SHA256SUMS, { status: 200 });
      }
      if (url.endsWith("0.15.0_manifest.json")) {
        return new Response(
          JSON.stringify({ version: 1, metadata: { protocol_versions: ["6.0"] } }),
          { status: 200 },
        );
      }
      return new Response("not found", { status: 404 });
    };

    const { deps, pending } = makeDeps(fetcher);
    const res = await handleRequest(
      new Request(
        "https://tf.ezghcloud.com/v1/providers/ezgamehost/ezghcloud/versions",
      ),
      deps,
    );
    await Promise.all(pending);
    expect(res.status).toBe(200);
    const body = (await res.json()) as {
      versions: Array<{
        version: string;
        protocols: string[];
        platforms: Array<{ os: string; arch: string }>;
      }>;
    };
    expect(body.versions.length).toBe(1);
    expect(body.versions[0].version).toBe("0.15.0");
    expect(body.versions[0].protocols).toEqual(["6.0"]);
    expect(body.versions[0].platforms).toEqual([
      { os: "darwin", arch: "amd64" },
      { os: "darwin", arch: "arm64" },
      { os: "linux", arch: "amd64" },
      { os: "linux", arch: "arm64" },
      { os: "windows", arch: "amd64" },
      { os: "windows", arch: "arm64" },
    ]);
  });
});
