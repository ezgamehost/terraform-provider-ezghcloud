import gpgPublicKey from "../../keys/release-signing.asc";
import { handleRequest } from "./registry";

function log(level: "info" | "error", fields: Record<string, unknown>): void {
  const payload = JSON.stringify({ level, ...fields });
  if (level === "error") {
    console.error(payload);
  } else {
    console.log(payload);
  }
}

export default {
  async fetch(
    request: Request,
    _env: Env,
    ctx: ExecutionContext,
  ): Promise<Response> {
    const start = Date.now();
    const url = new URL(request.url);
    try {
      const response = await handleRequest(request, {
        fetcher: (input, init) => fetch(input, init),
        cache: {
          match: (req) => caches.default.match(req),
          put: (req, res) => caches.default.put(req, res),
        },
        waitUntil: (promise) => ctx.waitUntil(promise),
        gpgPublicKey,
        log,
      });
      if (url.pathname !== "/health") {
        log("info", {
          message: "request completed",
          method: request.method,
          path: url.pathname,
          status: response.status,
          durationMs: Date.now() - start,
        });
      }
      return response;
    } catch (error) {
      log("error", {
        message: "unhandled error",
        method: request.method,
        path: url.pathname,
        error: error instanceof Error ? error.message : String(error),
      });
      return new Response(JSON.stringify({ errors: ["internal error"] }), {
        status: 500,
        headers: { "content-type": "application/json; charset=utf-8" },
      });
    }
  },
} satisfies ExportedHandler<Env>;
