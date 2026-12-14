import { ApiError, RequestTimeoutError } from '../api';

/**
 * R3-L-11: a failed load used to show the raw `err.message` ("Failed to fetch", an HTML 502
 * page, "Unauthorized"). This maps it to what happened and what to do about it.
 */
export function describeLoadError(err: unknown, what = '会话树'): string {
  if (err instanceof RequestTimeoutError) {
    return `加载${what}超时：服务端长时间没有响应，请稍后重试`;
  }
  if (err instanceof ApiError) {
    if (err.status === 401) return `加载${what}失败：登录已失效，请重新输入访问令牌`;
    if (err.status === 403) return `加载${what}失败：请求被拒绝（403），请检查反向代理或访问来源`;
    if (err.status >= 500) {
      const detail = err.message && !/^\s*</.test(err.message) && err.message.length <= 160 ? `：${err.message}` : '';
      return `加载${what}失败：服务端出错（HTTP ${err.status}）${detail}`;
    }
    return `加载${what}失败（HTTP ${err.status}）：${err.message}`;
  }
  if (err instanceof TypeError || (err instanceof Error && /network|fetch|load failed/i.test(err.message))) {
    return `加载${what}失败：无法连接到 AgentMux 服务，请检查网络或服务是否在运行`;
  }
  if (err instanceof Error && err.message) {
    return `加载${what}失败：${err.message}`;
  }
  return `加载${what}失败`;
}
