import { scanGroups } from './m3u8';

const FOREIGN_AD_MAX_SECONDS = 60;

/** 提取分片 URL 的源路径前缀（scheme://host/dir1/dir2），支持解包本站代理地址。 */
function extractOriginPrefix(line: string): string {
  let raw = line.trim();
  if (raw.startsWith('/api/proxy?') || raw.startsWith('/api/vod/media?')) {
    try {
      const inner = new URL(raw, 'http://localhost').searchParams.get('url');
      if (!inner) return '';
      raw = inner;
    } catch {
      return '';
    }
  }
  try {
    const u = new URL(raw);
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return '';
    const parts = u.pathname.split('/').filter(Boolean);
    const dirs = parts.length > 1 ? parts.slice(0, -1).slice(0, 2) : [];
    const base = `${u.protocol}//${u.host.toLowerCase()}`;
    return dirs.length ? `${base}/${dirs.join('/')}` : base;
  } catch {
    return '';
  }
}

/**
 * 剔除「异域/异路径短插入段」：当主片源前缀占总时长 ≥ 50% 时，
 * 将所有时长 ≤ 60s 且分片前缀全部不同于主前缀的 DISCONTINUITY 段落剔除
 * （覆盖魔都/360 等中插与片尾广告，且不误伤伪 DISCONTINUITY 同源多分组正片）。
 */
export function stripForeignAdGroups(m3u8Content: string): string {
  if (!m3u8Content || m3u8Content.includes('#EXT-X-STREAM-INF')) return m3u8Content;
  const lines = m3u8Content.split('\n');
  const isDisc = (l: string) => l.trim() === '#EXT-X-DISCONTINUITY';
  const isSegment = (l: string) => {
    const t = l.trim();
    return t !== '' && !t.startsWith('#');
  };

  const groups = scanGroups(lines, isDisc, isSegment);
  if (groups.length <= 1) return m3u8Content;

  const prefixDur = new Map<string, number>();
  let totalDur = 0;
  const groupPrefixes: string[][] = [];

  for (const g of groups) {
    const prefs: string[] = [];
    for (let i = g.start; i < g.end; i++) {
      if (isSegment(lines[i])) prefs.push(extractOriginPrefix(lines[i]));
    }
    groupPrefixes.push(prefs);
    totalDur += g.seconds;
    if (prefs.length > 0 && prefs[0] !== '' && prefs.every((p) => p === prefs[0])) {
      prefixDur.set(prefs[0], (prefixDur.get(prefs[0]) ?? 0) + g.seconds);
    }
  }

  let mainPrefix = '';
  let mainDur = 0;
  for (const [pref, dur] of prefixDur.entries()) {
    if (dur > mainDur) {
      mainDur = dur;
      mainPrefix = pref;
    }
  }
  if (!mainPrefix || totalDur <= 0 || mainDur < totalDur * 0.5) return m3u8Content;

  const drop = new Array<boolean>(lines.length).fill(false);
  groups.forEach((g, idx) => {
    if (g.count === 0 || g.seconds <= 0 || g.seconds > FOREIGN_AD_MAX_SECONDS) return;
    const prefs = groupPrefixes[idx];
    if (!prefs.every((p) => p !== '' && p !== mainPrefix)) return;
    if (g.discLine >= 0) drop[g.discLine] = true;
    for (let i = g.start; i < g.end; i++) {
      const t = lines[i].trim();
      if (t.startsWith('#EXT-X-KEY') || t.startsWith('#EXT-X-MAP') || t === '#EXT-X-ENDLIST') continue;
      drop[i] = true;
    }
  });

  if (!drop.some(Boolean)) return m3u8Content;
  return lines.filter((_, idx) => !drop[idx]).join('\n');
}

/** 清除末个分片之后的孤立 DISCONTINUITY（例如片尾广告剔除后残留的边界标记） */
export function stripTrailingDisc(content: string): string {
  const lines = content.split('\n');
  let lastSeg = -1;
  for (let i = lines.length - 1; i >= 0; i--) {
    const t = lines[i].trim();
    if (t !== '' && !t.startsWith('#')) {
      lastSeg = i;
      break;
    }
  }
  if (lastSeg < 0) return content;
  const kept = lines.filter((l, i) => !(i > lastSeg && l.trim() === '#EXT-X-DISCONTINUITY'));
  return kept.length === lines.length ? content : kept.join('\n');
}
