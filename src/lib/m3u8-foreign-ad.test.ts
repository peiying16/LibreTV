import { describe, expect, it } from 'vitest';
import { stripAdGroups } from './m3u8';

describe('stripAdGroups · 异域短插播广告（魔都/360 结构）', () => {
  function segs(prefix: string, count: number, dur = 4): string[] {
    const out: string[] = [];
    for (let i = 0; i < count; i++) out.push(`#EXTINF:${dur},`, `${prefix}/s${i}.ts`);
    return out;
  }

  it('多分段正片夹异域中插与片尾广告：广告剔除、正片与 ENDLIST 保留、无尾部 DISCONTINUITY', () => {
    const lines = [
      '#EXTM3U',
      ...segs('https://bf.modujx11.com/20260522/I9mznwSZ/1056kb/hls', 10, 4),
      '#EXT-X-DISCONTINUITY',
      ...segs('https://bf.modujx11.com/20260522/I9mznwSZ/1056kb/hls', 10, 4),
      '#EXT-X-DISCONTINUITY',
      ...segs('https://bf.modujx15.com/20261119/40ymQkns/10137kb/hls', 6, 3),
      '#EXT-X-DISCONTINUITY',
      ...segs('https://bf.modujx11.com/20260522/I9mznwSZ/1056kb/hls', 10, 4),
      '#EXT-X-DISCONTINUITY',
      ...segs('https://bf.modujx15.com/20261119/40ymQkns/10137kb/hls', 6, 3),
      '#EXT-X-ENDLIST',
    ].join('\n');

    const out = stripAdGroups(lines);
    expect(out).not.toContain('40ymQkns');
    expect(out).toContain('I9mznwSZ');
    expect(out).toContain('#EXT-X-ENDLIST');
    const outLines = out.split('\n');
    expect(outLines[outLines.length - 2]).not.toBe('#EXT-X-DISCONTINUITY');
  });

  it('经 /api/proxy 或 /api/vod/media 代理改写后的异域广告同样剔除', () => {
    const wrapProxy = (u: string) => `/api/proxy?url=${encodeURIComponent(u)}`;
    const wrapVod = (u: string) => `/api/vod/media?root=${encodeURIComponent('https://a/index.m3u8')}&url=${encodeURIComponent(u)}&expires=999&sig=abc`;
    const lines = [
      '#EXTM3U',
      '#EXTINF:40,',
      wrapProxy('https://vod1.maowushi.com/20261129/DOCXe70f/hls/a.ts'),
      '#EXTINF:40,',
      wrapProxy('https://vod1.maowushi.com/20261129/DOCXe70f/hls/b.ts'),
      '#EXT-X-DISCONTINUITY',
      '#EXTINF:17.57,',
      wrapVod('https://vod.360zyx.vip/20261119/ODbur2pn/hls/ad.ts'),
      '#EXT-X-DISCONTINUITY',
      '#EXTINF:40,',
      wrapProxy('https://vod1.maowushi.com/20261129/DOCXe70f/hls/c.ts'),
      '#EXT-X-ENDLIST',
    ].join('\n');

    const out = stripAdGroups(lines);
    expect(out).not.toContain('ODbur2pn');
    expect(out).toContain('DOCXe70f');
  });

  it('同前缀伪 DISCONTINUITY 多分段正片原样保留', () => {
    const lines = ['#EXTM3U'];
    for (let b = 0; b < 6; b++) {
      if (b > 0) lines.push('#EXT-X-DISCONTINUITY');
      lines.push(...segs('https://v13.wsyzyts.vip/202611/07/TBSttNCVya27/video/2000k_1080/hls', 4, 2));
    }
    lines.push('#EXT-X-ENDLIST');
    const raw = lines.join('\n');
    expect(stripAdGroups(raw)).toBe(raw);
  });
});
