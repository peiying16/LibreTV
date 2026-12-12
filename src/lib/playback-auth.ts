import crypto from 'node:crypto';
import { getPassword, isPasswordConfigured } from '@/lib/auth';

/** AirPlay 接收端没有浏览器 Cookie，只授予单个媒体 URL 的限时读取权限。 */
export interface PlaybackClaims {
  expiresAt: number;
  adFilter: boolean;
}

export const PLAYBACK_TTL_MS = 6 * 60 * 60 * 1000;

function getSecret(): string {
  if (process.env.PROXY_SECRET) return process.env.PROXY_SECRET;
  return crypto.createHash('sha256').update(getPassword() + ':libretv::session-salt').digest('hex');
}

function hmac(payload: string): string {
  return crypto.createHmac('sha256', getSecret()).update(payload).digest('hex');
}

export function signPlaybackToken(url: string, claims: PlaybackClaims): string {
  const payload = `${claims.expiresAt}.${claims.adFilter ? 1 : 0}`;
  return `${payload}.${hmac(`playback:${payload}:${url}`)}`;
}

export function verifyPlaybackToken(token: string | null, url: string): PlaybackClaims | null {
  if (!isPasswordConfigured() || !token) return null;
  const match = /^(\d+)\.([01])\.([a-f0-9]{64})$/.exec(token);
  if (!match) return null;
  const expiresAt = Number(match[1]);
  if (!Number.isSafeInteger(expiresAt) || expiresAt <= Date.now()) return null;
  const claims = { expiresAt, adFilter: match[2] === '1' };
  const expected = signPlaybackToken(url, claims);
  return token.length === expected.length &&
    crypto.timingSafeEqual(Buffer.from(token), Buffer.from(expected)) ? claims : null;
}

export function signedPlaybackUrl(url: string, claims: PlaybackClaims): string {
  return `/api/proxy?${new URLSearchParams({ url, playback: signPlaybackToken(url, claims) })}`;
}
