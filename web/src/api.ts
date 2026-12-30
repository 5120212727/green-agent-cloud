export class ApiError extends Error {
  constructor(readonly status: number) {
    super("HTTP " + status);
  }
}
export type ProjectMethod = "GET" | "POST" | "PATCH" | "DELETE";
export type ResourcePath =
  "projects" | `projects/${string}` | `tasks/${string}`;
export function api<T>(
  path: ResourcePath,
  body: object | undefined,
  token: string,
  method: ProjectMethod,
): Promise<T>;
export function api(
  path: "auth/logout",
  body: object,
  token: string,
): Promise<void>;
export function api<T>(
  path: "auth/login" | "auth/register" | "auth/me",
  body?: object,
  token?: string,
): Promise<T>;
export async function api(
  path: string,
  body?: object,
  token?: string,
  method?: ProjectMethod,
): Promise<unknown> {
  const headers = new Headers();
  if (token) headers.set("Authorization", "Bearer " + token);
  if (body) headers.set("Content-Type", "application/json");
  const response = await fetch("/api/v1/" + path, {
    method: method ?? (body ? "POST" : "GET"),
    headers,
    body: JSON.stringify(body),
    cache: "no-store",
    redirect: "error",
    signal: AbortSignal.timeout(10000),
  });
  if (!response.ok) throw new ApiError(response.status);
  return response.status === 204 ? undefined : response.json();
}
