import { notFound } from 'next/navigation';
import { isSiteLocale } from '@/lib/site-locales';
import { DiveHome } from '@/components/home/dive-home';

export default async function HomePage({
  params,
}: {
  params: Promise<{ lang: string }>;
}) {
  const { lang } = await params;
  if (!isSiteLocale(lang)) notFound();

  return <DiveHome locale={lang} />;
}
