export const PROVIDER_NAMESPACE = "ezgamehost";
export const PROVIDER_TYPE = "ezghcloud";
export const GITHUB_OWNER = "ezgamehost";
export const GITHUB_REPO = "terraform-provider-ezghcloud";
export const BINARY_PREFIX = "terraform-provider-ezghcloud";
export const DEFAULT_PROTOCOLS: readonly string[] = ["6.0"];

// 16-char uppercase long GPG key ID for fingerprint 082E86B6B4C657BF928F0259C5ACE64236843174.
export const GPG_KEY_ID = "C5ACE64236843174";
export const GPG_KEY_SOURCE = "EZGH Cloud";
export const GPG_KEY_SOURCE_URL =
  "https://github.com/ezgamehost/terraform-provider-ezghcloud/blob/main/keys/release-signing.asc";

export const USER_AGENT = "ezghcloud-tf-registry/1.0";
export const VERSIONS_CACHE_TTL_SECONDS = 300;
export const DOWNLOAD_CACHE_TTL_SECONDS = 86400;
export const DISCOVERY_CACHE_TTL_SECONDS = 3600;
export const MAX_RELEASE_PAGES = 5;
export const MAX_MANIFEST_FETCHES = 15;
export const MAX_FALLBACK_TAGS = 25;

export interface GitHubAsset {
  name: string;
  browser_download_url?: string;
}

export interface GitHubRelease {
  tag_name: string;
  draft?: boolean;
  prerelease?: boolean;
  assets?: GitHubAsset[];
}

export interface Platform {
  os: string;
  arch: string;
}

export interface ProviderVersionEntry {
  version: string;
  protocols: string[];
  platforms: Platform[];
}

export interface VersionsResponse {
  versions: ProviderVersionEntry[];
}

export interface DownloadResponse {
  protocols: string[];
  os: string;
  arch: string;
  filename: string;
  download_url: string;
  shasums_url: string;
  shasums_signature_url: string;
  shasum: string;
  signing_keys: {
    gpg_public_keys: Array<{
      key_id: string;
      ascii_armor: string;
      source: string;
      source_url: string;
    }>;
  };
}

export type Route =
  | { kind: "discovery" }
  | { kind: "health" }
  | { kind: "versions"; namespace: string; type: string }
  | {
      kind: "download";
      namespace: string;
      type: string;
      version: string;
      os: string;
      arch: string;
    };

export interface CacheLike {
  match(request: Request): Promise<Response | undefined>;
  put(request: Request, response: Response): Promise<void>;
}

export type Fetcher = (
  input: RequestInfo | URL,
  init?: RequestInit,
) => Promise<Response>;

export interface RegistryDeps {
  fetcher: Fetcher;
  cache: CacheLike | null;
  waitUntil: (promise: Promise<unknown>) => void;
  gpgPublicKey: string;
  log?: (level: "info" | "error", fields: Record<string, unknown>) => void;
}

const SEMVER_RE =
  /^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/;
const PLATFORM_PART_RE = /^[a-z0-9]+$/;
const SHA256_LINE_RE = /^([0-9a-fA-F]{64})\s+\*?(.+)$/;

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

export function isKnownProvider(namespace: string, type: string): boolean {
  return namespace === PROVIDER_NAMESPACE && type === PROVIDER_TYPE;
}

export function isValidVersion(version: string): boolean {
  return SEMVER_RE.test(version);
}

export function isValidPlatformPart(part: string): boolean {
  return PLATFORM_PART_RE.test(part);
}

export function compareSemverDesc(a: string, b: string): number {
  const ma = a.match(SEMVER_RE);
  const mb = b.match(SEMVER_RE);
  if (!ma || !mb) {
    return b.localeCompare(a);
  }
  for (let i = 1; i <= 3; i++) {
    const diff = Number(mb[i]) - Number(ma[i]);
    if (diff !== 0) {
      return diff;
    }
  }
  const preA = ma[4];
  const preB = mb[4];
  if (!preA && preB) return -1;
  if (preA && !preB) return 1;
  if (preA && preB) return preB.localeCompare(preA);
  return 0;
}

export function matchRoute(pathname: string): Route | null {
  if (pathname === "/.well-known/terraform.json") {
    return { kind: "discovery" };
  }
  if (pathname === "/health") {
    return { kind: "health" };
  }

  const versionsMatch = pathname.match(
    /^\/v1\/providers\/([^/]+)\/([^/]+)\/versions$/,
  );
  if (versionsMatch) {
    return {
      kind: "versions",
      namespace: decodePathSegment(versionsMatch[1]),
      type: decodePathSegment(versionsMatch[2]),
    };
  }

  const downloadMatch = pathname.match(
    /^\/v1\/providers\/([^/]+)\/([^/]+)\/([^/]+)\/download\/([^/]+)\/([^/]+)$/,
  );
  if (downloadMatch) {
    return {
      kind: "download",
      namespace: decodePathSegment(downloadMatch[1]),
      type: decodePathSegment(downloadMatch[2]),
      version: decodePathSegment(downloadMatch[3]),
      os: decodePathSegment(downloadMatch[4]),
      arch: decodePathSegment(downloadMatch[5]),
    };
  }

  return null;
}

function decodePathSegment(segment: string): string {
  try {
    return decodeURIComponent(segment);
  } catch {
    return segment;
  }
}

export function stripLeadingV(tagName: string): string {
  return tagName.startsWith("v") ? tagName.slice(1) : tagName;
}

export function parsePlatformsFromAssets(
  version: string,
  assets: readonly GitHubAsset[],
): Platform[] {
  const re = new RegExp(
    `^${escapeRegExp(BINARY_PREFIX)}_${escapeRegExp(version)}_([a-z0-9]+)_([a-z0-9]+)\\.zip$`,
  );
  const seen = new Set<string>();
  const platforms: Platform[] = [];

  for (const asset of assets) {
    const match = asset.name.match(re);
    if (!match) {
      continue;
    }
    const os = match[1];
    const arch = match[2];
    const key = `${os}/${arch}`;
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    platforms.push({ os, arch });
  }

  platforms.sort((a, b) =>
    a.os === b.os ? a.arch.localeCompare(b.arch) : a.os.localeCompare(b.os),
  );
  return platforms;
}

export function parseManifestProtocols(jsonText: string): string[] | null {
  try {
    const parsed: unknown = JSON.parse(jsonText);
    if (!parsed || typeof parsed !== "object") {
      return null;
    }
    const metadata = (parsed as { metadata?: unknown }).metadata;
    if (!metadata || typeof metadata !== "object") {
      return null;
    }
    const versions = (metadata as { protocol_versions?: unknown })
      .protocol_versions;
    if (!Array.isArray(versions) || versions.length === 0) {
      return null;
    }
    const valid = versions.filter(
      (v): v is string => typeof v === "string" && /^[0-9]+\.[0-9]+$/.test(v),
    );
    return valid.length > 0 ? valid : null;
  } catch {
    return null;
  }
}

export function parseSha256Sums(text: string): Map<string, string> {
  const sums = new Map<string, string>();
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) {
      continue;
    }
    const match = line.match(SHA256_LINE_RE);
    if (!match) {
      continue;
    }
    const hash = match[1].toLowerCase();
    const filename = match[2].trim();
    if (filename) {
      sums.set(filename, hash);
    }
  }
  return sums;
}

export function parseNextLink(linkHeader: string | null): string | null {
  if (!linkHeader) {
    return null;
  }
  for (const part of linkHeader.split(",")) {
    const match = part.match(/<([^>]+)>;\s*rel="next"/);
    if (match && match[1].startsWith("https://api.github.com/")) {
      return match[1];
    }
  }
  return null;
}

/**
 * Extracts semver version tags (without leading "v") from a git smart-HTTP
 * `/info/refs?service=git-upload-pack` advertisement, sorted newest first.
 */
export function parseGitTagRefs(text: string): string[] {
  const versions = new Set<string>();
  const re = /refs\/tags\/(v?[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)(?:\^{})?(?=[\s\0\r\n]|$)/g;
  for (const match of text.matchAll(re)) {
    const version = stripLeadingV(match[1]);
    if (isValidVersion(version)) {
      versions.add(version);
    }
  }
  return [...versions].sort(compareSemverDesc);
}

export function releaseAssetUrl(version: string, filename: string): string {
  return `https://github.com/${GITHUB_OWNER}/${GITHUB_REPO}/releases/download/v${version}/${filename}`;
}

export function normalizeAsciiArmor(key: string): string {
  return key.replace(/\r\n/g, "\n").trim() + "\n";
}

function jsonResponse(
  body: unknown,
  status = 200,
  extraHeaders: Record<string, string> = {},
): Response {
  const headers = new Headers({
    "content-type": "application/json; charset=utf-8",
    ...extraHeaders,
  });
  return new Response(JSON.stringify(body), { status, headers });
}

function maybeHeadResponse(method: string, response: Response): Response {
  if (method !== "HEAD") {
    return response;
  }
  return new Response(null, {
    status: response.status,
    statusText: response.statusText,
    headers: response.headers,
  });
}

function canonicalCacheKey(url: URL): Request {
  const canonical = new URL(url.pathname, url.origin);
  return new Request(canonical.toString(), { method: "GET" });
}

async function fetchManifestProtocols(
  url: string,
  fetcher: Fetcher,
): Promise<string[]> {
  try {
    const response = await fetcher(url, {
      headers: { "user-agent": USER_AGENT },
      cf: { cacheTtl: DOWNLOAD_CACHE_TTL_SECONDS, cacheEverything: true },
    } as RequestInit);
    if (!response.ok) {
      return [...DEFAULT_PROTOCOLS];
    }
    const text = await response.text();
    return parseManifestProtocols(text) ?? [...DEFAULT_PROTOCOLS];
  } catch {
    return [...DEFAULT_PROTOCOLS];
  }
}

async function fetchAllReleasesViaApi(fetcher: Fetcher): Promise<
  | { ok: true; releases: GitHubRelease[] }
  | { ok: false; status: number; detail: string }
> {
  const releases: GitHubRelease[] = [];
  let nextUrl: string | null =
    `https://api.github.com/repos/${GITHUB_OWNER}/${GITHUB_REPO}/releases?per_page=100`;

  for (let page = 0; page < MAX_RELEASE_PAGES && nextUrl; page++) {
    const response = await fetcher(nextUrl, {
      headers: {
        "user-agent": USER_AGENT,
        accept: "application/vnd.github+json",
        "x-github-api-version": "2022-11-28",
      },
    });

    if (!response.ok) {
      return {
        ok: false,
        status: response.status,
        detail: `GitHub API returned ${response.status}`,
      };
    }

    const pageData: unknown = await response.json();
    if (!Array.isArray(pageData)) {
      return {
        ok: false,
        status: 502,
        detail: "GitHub API returned non-array releases payload",
      };
    }

    releases.push(...(pageData as GitHubRelease[]));
    nextUrl = parseNextLink(response.headers.get("link"));
  }

  return { ok: true, releases };
}

/**
 * Fallback release discovery via github.com (not api.github.com) so shared
 * Cloudflare egress IPs hitting GitHub's 60/hr unauthenticated API limit still
 * serve accurate published releases. Draft releases return 404 on SHA256SUMS
 * and are excluded.
 */
async function fetchReleasesViaGitAndChecksums(fetcher: Fetcher): Promise<
  | { ok: true; releases: GitHubRelease[] }
  | { ok: false; status: number; detail: string }
> {
  const refsUrl = `https://github.com/${GITHUB_OWNER}/${GITHUB_REPO}.git/info/refs?service=git-upload-pack`;
  const refsRes = await fetcher(refsUrl, {
    headers: { "user-agent": USER_AGENT },
  });
  if (!refsRes.ok) {
    return {
      ok: false,
      status: refsRes.status,
      detail: `GitHub git refs returned ${refsRes.status}`,
    };
  }

  const tags = parseGitTagRefs(await refsRes.text()).slice(0, MAX_FALLBACK_TAGS);
  const resolved = await Promise.all(
    tags.map(async (version): Promise<GitHubRelease | null> => {
      const sumsUrl = releaseAssetUrl(
        version,
        `${BINARY_PREFIX}_${version}_SHA256SUMS`,
      );
      try {
        const res = await fetcher(sumsUrl, {
          headers: { "user-agent": USER_AGENT },
          cf: { cacheTtl: DOWNLOAD_CACHE_TTL_SECONDS, cacheEverything: true },
        } as RequestInit);
        if (!res.ok) {
          return null;
        }
        const sums = parseSha256Sums(await res.text());
        const assets: GitHubAsset[] = [...sums.keys()].map((name) => ({
          name,
          browser_download_url: releaseAssetUrl(version, name),
        }));
        return {
          tag_name: `v${version}`,
          draft: false,
          assets,
        };
      } catch {
        return null;
      }
    }),
  );

  return {
    ok: true,
    releases: resolved.filter((r): r is GitHubRelease => r !== null),
  };
}

export async function buildVersionsPayload(
  releases: readonly GitHubRelease[],
  fetcher: Fetcher,
): Promise<VersionsResponse> {
  const candidates: Array<{
    version: string;
    platforms: Platform[];
    manifestUrl: string | null;
  }> = [];

  for (const release of releases) {
    if (release.draft) {
      continue;
    }
    if (!release.tag_name) {
      continue;
    }
    const version = stripLeadingV(release.tag_name);
    if (!isValidVersion(version)) {
      continue;
    }
    const assets = Array.isArray(release.assets) ? release.assets : [];
    const platforms = parsePlatformsFromAssets(version, assets);
    if (platforms.length === 0) {
      continue;
    }

    const manifestName = `${BINARY_PREFIX}_${version}_manifest.json`;
    const manifestAsset = assets.find((a) => a.name === manifestName);
    const manifestUrl = manifestAsset
      ? manifestAsset.browser_download_url ||
        releaseAssetUrl(version, manifestName)
      : null;

    candidates.push({ version, platforms, manifestUrl });
  }

  candidates.sort((a, b) => compareSemverDesc(a.version, b.version));

  const versions = await Promise.all(
    candidates.map(async (candidate, index): Promise<ProviderVersionEntry> => {
      const protocols =
        candidate.manifestUrl && index < MAX_MANIFEST_FETCHES
          ? await fetchManifestProtocols(candidate.manifestUrl, fetcher)
          : [...DEFAULT_PROTOCOLS];
      return {
        version: candidate.version,
        protocols,
        platforms: candidate.platforms,
      };
    }),
  );

  return { versions };
}

async function handleVersions(
  request: Request,
  url: URL,
  namespace: string,
  type: string,
  deps: RegistryDeps,
): Promise<Response> {
  if (!isKnownProvider(namespace, type)) {
    return jsonResponse({ errors: ["provider not found"] }, 404);
  }

  const cacheKey = canonicalCacheKey(url);
  if (deps.cache) {
    const cached = await deps.cache.match(cacheKey);
    if (cached) {
      return maybeHeadResponse(request.method, cached);
    }
  }

  let result = await fetchAllReleasesViaApi(deps.fetcher);
  if (!result.ok && (result.status === 403 || result.status === 429)) {
    deps.log?.("info", {
      message: "GitHub API rate-limited; falling back to github.com git refs",
      upstreamStatus: result.status,
    });
    result = await fetchReleasesViaGitAndChecksums(deps.fetcher);
  }

  if (!result.ok) {
    deps.log?.("error", {
      message: "failed to fetch GitHub releases",
      upstreamStatus: result.status,
      detail: result.detail,
    });
    const status = result.status === 429 ? 503 : 502;
    return jsonResponse({ errors: ["upstream release listing failed"] }, status);
  }

  const payload = await buildVersionsPayload(result.releases, deps.fetcher);
  const response = jsonResponse(payload, 200, {
    "cache-control": `public, max-age=${VERSIONS_CACHE_TTL_SECONDS}`,
  });

  if (deps.cache) {
    deps.waitUntil(deps.cache.put(cacheKey, response.clone()));
  }

  return maybeHeadResponse(request.method, response);
}

async function handleDownload(
  request: Request,
  url: URL,
  namespace: string,
  type: string,
  version: string,
  os: string,
  arch: string,
  deps: RegistryDeps,
): Promise<Response> {
  if (
    !isKnownProvider(namespace, type) ||
    !isValidVersion(version) ||
    !isValidPlatformPart(os) ||
    !isValidPlatformPart(arch)
  ) {
    return jsonResponse({ errors: ["provider package not found"] }, 404);
  }

  const cacheKey = canonicalCacheKey(url);
  if (deps.cache) {
    const cached = await deps.cache.match(cacheKey);
    if (cached) {
      return maybeHeadResponse(request.method, cached);
    }
  }

  const filename = `${BINARY_PREFIX}_${version}_${os}_${arch}.zip`;
  const shasumsFilename = `${BINARY_PREFIX}_${version}_SHA256SUMS`;
  const shasumsSigFilename = `${shasumsFilename}.sig`;
  const manifestFilename = `${BINARY_PREFIX}_${version}_manifest.json`;

  const shasumsUrl = releaseAssetUrl(version, shasumsFilename);
  const shasumsSigUrl = releaseAssetUrl(version, shasumsSigFilename);
  const downloadUrl = releaseAssetUrl(version, filename);
  const manifestUrl = releaseAssetUrl(version, manifestFilename);

  const [shasumsResponse, protocols] = await Promise.all([
    deps.fetcher(shasumsUrl, {
      headers: { "user-agent": USER_AGENT },
      cf: { cacheTtl: DOWNLOAD_CACHE_TTL_SECONDS, cacheEverything: true },
    } as RequestInit),
    fetchManifestProtocols(manifestUrl, deps.fetcher),
  ]);

  if (shasumsResponse.status === 404) {
    return jsonResponse({ errors: ["provider version not found"] }, 404);
  }
  if (!shasumsResponse.ok) {
    deps.log?.("error", {
      message: "failed to fetch SHA256SUMS",
      version,
      upstreamStatus: shasumsResponse.status,
    });
    return jsonResponse({ errors: ["upstream checksum fetch failed"] }, 502);
  }

  const shasumsText = await shasumsResponse.text();
  const sums = parseSha256Sums(shasumsText);
  const shasum = sums.get(filename);
  if (!shasum) {
    return jsonResponse(
      { errors: [`platform ${os}/${arch} not found for version ${version}`] },
      404,
    );
  }

  const body: DownloadResponse = {
    protocols,
    os,
    arch,
    filename,
    download_url: downloadUrl,
    shasums_url: shasumsUrl,
    shasums_signature_url: shasumsSigUrl,
    shasum,
    signing_keys: {
      gpg_public_keys: [
        {
          key_id: GPG_KEY_ID,
          ascii_armor: normalizeAsciiArmor(deps.gpgPublicKey),
          source: GPG_KEY_SOURCE,
          source_url: GPG_KEY_SOURCE_URL,
        },
      ],
    },
  };

  const response = jsonResponse(body, 200, {
    "cache-control": `public, max-age=${DOWNLOAD_CACHE_TTL_SECONDS}`,
  });

  if (deps.cache) {
    deps.waitUntil(deps.cache.put(cacheKey, response.clone()));
  }

  return maybeHeadResponse(request.method, response);
}

export async function handleRequest(
  request: Request,
  deps: RegistryDeps,
): Promise<Response> {
  if (request.method !== "GET" && request.method !== "HEAD") {
    return jsonResponse({ errors: ["method not allowed"] }, 405, {
      allow: "GET, HEAD",
    });
  }

  const url = new URL(request.url);
  const route = matchRoute(url.pathname);
  if (!route) {
    return jsonResponse({ errors: ["not found"] }, 404);
  }

  switch (route.kind) {
    case "discovery":
      return maybeHeadResponse(
        request.method,
        jsonResponse({ "providers.v1": "/v1/providers/" }, 200, {
          "cache-control": `public, max-age=${DISCOVERY_CACHE_TTL_SECONDS}`,
        }),
      );

    case "health":
      return maybeHeadResponse(
        request.method,
        jsonResponse({ ok: true }, 200, { "cache-control": "no-store" }),
      );

    case "versions":
      return handleVersions(
        request,
        url,
        route.namespace,
        route.type,
        deps,
      );

    case "download":
      return handleDownload(
        request,
        url,
        route.namespace,
        route.type,
        route.version,
        route.os,
        route.arch,
        deps,
      );
  }
}
