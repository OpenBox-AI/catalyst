/** The CLI permits plain HTTP for a local deployment. Desktop enables it in development. */
export function isDevLoopbackUrl(raw: string): boolean {
  if (!import.meta.env.DEV || !raw.startsWith("http://") || /[\s\\]/.test(raw)) return false;
  try {
    const { hostname, username, password } = new URL(raw);
    const loopback = hostname === "localhost" || hostname === "[::1]" || /^127\.\d+\.\d+\.\d+$/.test(hostname);
    return loopback && !username && !password;
  } catch {
    return false;
  }
}
