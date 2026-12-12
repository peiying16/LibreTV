'use client';

import { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { matchingFavorite, useLibrary } from '@/lib/library-client';
import type { LibraryItem } from '@/lib/library-types';
import type { SourceConfig } from '@/lib/types';

/**
 * 播放页与服务器收藏资料库集成：
 * - 读取收藏记录，并在取消收藏后保留当前会话的剧集列表直到离开页面；
 * - 控制是否需要向采集站拉取详情；
 * - 通过 `/api/vod/open` 取得带签名的 Go 后端播放流地址。
 */
export function useWatchLibrary(
  verified: boolean,
  source: SourceConfig | undefined,
  vodId: string,
) {
  const library = useLibrary(verified);
  const favorite = matchingFavorite(library.data?.items, source, vodId);
  // 取消收藏时保留当前播放会话的剧集列表，避免页面突然丢失选集
  const [snapshot, setSnapshot] = useState<LibraryItem | undefined>();
  useEffect(() => {
    if (favorite?.episodes.length) setSnapshot(favorite);
  }, [favorite]);

  const saved = favorite?.episodes.length
    ? favorite
    : matchingFavorite(snapshot ? [snapshot] : [], source, vodId);

  const savedEpisodes = useMemo(
    () => (saved?.episodes.length ? saved.episodes.map((ep) => ep.url) : undefined),
    [saved],
  );

  return {
    isLoading: library.isLoading,
    favorite,
    savedEpisodes,
    detailEnabled: Boolean(source && vodId && verified && !library.isLoading && !saved?.episodes.length),
  };
}

export function useVodPlaybackStream(verified: boolean, currentUrl: string) {
  return useQuery({
    queryKey: ['vod-playback', currentUrl],
    enabled: Boolean(verified && currentUrl),
    queryFn: async ({ signal }) => {
      const response = await fetch('/api/vod/open', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ url: currentUrl }),
        signal,
      });
      if (!response.ok) throw new Error('无法取得播放地址');
      return ((await response.json()) as { url: string }).url;
    },
    staleTime: Infinity,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
}
