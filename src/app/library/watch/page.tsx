'use client';
import { Suspense, useEffect } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import { useAuth } from '@/components/auth';
import { useLibrary } from '@/lib/library-client';

function OpenEpisode() {
  const params = useSearchParams(), router = useRouter(), { verified } = useAuth();
  const library = useLibrary(verified);
  const item = library.data?.items.find(row => row.id === params.get('item'));
  const episode = item?.episodes.find(row => row.id === params.get('episode')) ?? item?.episodes[Number(params.get('index')) || 0];
  useEffect(() => {
    if (!item || !episode) return;
    const query = new URLSearchParams({ source: item.source.key, sourceUrl: item.source.url, id: item.vodId, title: item.title, index: String(episode.ordinal), url: episode.url });
    if (episode.position > 0) query.set('position', String(episode.position));
    router.replace('/watch?' + query);
  }, [item, episode, router]);
  return <main className="p-6">{library.isLoading || episode ? '正在打开影片…' : '没有可播放的收藏剧集'}</main>;
}
export default function LibraryWatchPage() { return <Suspense><OpenEpisode /></Suspense>; }
