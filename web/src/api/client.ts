import type {
  ActionKind,
  ApiArchiveResponse,
  ApiBoardResponse,
  ApiFileResponse,
  ApiLoginState,
  ApiModelsResponse,
  ApiRecordResponse,
  ApiResult,
  ApiSetupResponse,
  ApiUsageResponse,
} from "./types";

export class ApiError extends Error {
  readonly status: number;
  readonly payload?: unknown;

  constructor(status: number, message: string, payload?: unknown) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.payload = payload;
  }
}

export interface ArchiveQuery {
  window?: string;
  state?: string;
  q?: string;
  page?: number;
}

export class ApiClient {
  readonly apiPrefix: string;

  constructor(apiPrefix: string) {
    this.apiPrefix = apiPrefix.replace(/\/+$/, "");
  }

  private async request<T>(path: string, init?: RequestInit): Promise<T> {
    const res = await fetch(`${this.apiPrefix}${path}`, {
      credentials: "same-origin",
      ...init,
    });
    const text = await res.text();
    let parsed: unknown = null;
    if (text) {
      try {
        parsed = JSON.parse(text);
      } catch {
        if (!res.ok) {
          throw new ApiError(res.status, text || `HTTP ${res.status}`);
        }
        throw new ApiError(res.status, "Invalid JSON response");
      }
    }
    if (!res.ok) {
      const msg =
        parsed && typeof parsed === "object" && "error" in parsed && typeof (parsed as { error: unknown }).error === "string"
          ? (parsed as { error: string }).error
          : `HTTP ${res.status}`;
      throw new ApiError(res.status, msg, parsed);
    }
    return parsed as T;
  }

  async getBoard(signal?: AbortSignal): Promise<ApiBoardResponse> {
    return this.request<ApiBoardResponse>("/board", { signal });
  }

  async getArchive(params: ArchiveQuery, signal?: AbortSignal): Promise<ApiArchiveResponse> {
    const qs = new URLSearchParams();
    if (params.window) qs.set("window", params.window);
    if (params.state && params.state !== "all") qs.set("state", params.state);
    if (params.q) qs.set("q", params.q);
    if (params.page && params.page > 1) qs.set("page", String(params.page));
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return this.request<ApiArchiveResponse>(`/archive${suffix}`, { signal });
  }

  async getUsage(signal?: AbortSignal): Promise<ApiUsageResponse> {
    return this.request<ApiUsageResponse>("/usage", { signal });
  }

  async getRecord(id: string, signal?: AbortSignal): Promise<ApiRecordResponse> {
    return this.request<ApiRecordResponse>(`/records/${encodeURIComponent(id)}`, { signal });
  }

  async getModels(signal?: AbortSignal): Promise<ApiModelsResponse> {
    return this.request<ApiModelsResponse>("/setup/models", { signal });
  }

  async getSetup(signal?: AbortSignal): Promise<ApiSetupResponse> {
    return this.request<ApiSetupResponse>("/setup", { signal });
  }

  async getSetupLogin(account: string, signal?: AbortSignal): Promise<ApiLoginState> {
    const qs = account ? `?account=${encodeURIComponent(account)}` : "";
    return this.request<ApiLoginState>(`/setup/login${qs}`, { signal });
  }

  async getSetupFile(kind: string, name = "", signal?: AbortSignal): Promise<ApiFileResponse> {
    const qs = new URLSearchParams({ kind });
    if (name) qs.set("name", name);
    return this.request<ApiFileResponse>(`/setup/file?${qs.toString()}`, { signal });
  }

  async postSetup<T = ApiResult>(action: string, body: unknown = {}): Promise<T> {
    return this.request<T>(`/setup/${action}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  }

  async postAction(
    kind: ActionKind,
    body: { id?: string; asked?: string; model?: string } = {},
  ): Promise<ApiResult> {
    return this.request<ApiResult>(`/actions/${encodeURIComponent(kind)}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  }
}

export function formatNumber(n: number): string {
  return new Intl.NumberFormat("en-US").format(Math.round(n));
}

export function formatSeconds(sec: number): string {
  if (!Number.isFinite(sec) || sec <= 0) return "0s";
  const s = Math.round(sec);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  const remS = s % 60;
  if (m < 60) return remS === 0 ? `${m}m` : `${m}m ${remS}s`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  return remM === 0 ? `${h}h` : `${h}h ${remM}m`;
}
