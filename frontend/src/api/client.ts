import ky, { HTTPError } from "ky";
import { logger } from "../lib/logger";
import { API_BASE_URL } from "./baseUrl";

export const apiClient = ky.create({
  prefix: API_BASE_URL,
  headers: {
    "Content-Type": "application/json",
  },
  hooks: {
    beforeError: [
      (state) => {
        const { error } = state;
        if (error instanceof HTTPError) {
          const { response } = error;
          // ky v2 pre-parses the response body into `error.data` before
          // beforeError runs; `response.json()` no longer works because the
          // body is already consumed.
          const body = (error.data ?? {}) as {
            message?: string;
            error?: string | { message?: string };
          };
          const nestedError =
            typeof body.error === "object" && body.error !== null
              ? body.error.message
              : typeof body.error === "string"
                ? body.error
                : undefined;
          const message = body.message || nestedError || error.message;
          logger.error(`API ${response.url} failed: ${response.status}`, message);
          error.message = message;
        } else {
          logger.error("Network request failed", error.message);
        }
        return error;
      },
    ],
  },
});
