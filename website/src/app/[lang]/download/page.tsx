import type { Metadata } from 'next';
import { notFound } from 'next/navigation';
import { DownloadPageView } from '@/components/download/download-page-view';
import { buildDownloadMetadata } from '@/lib/compliance-metadata';
import { SITE_LOCALES, isSiteLocale } from '@/lib/site-locales';

export function generateStaticParams() {
  return SITE_LOCALES.map((lang) => ({ lang }));
}

export async function generateMetadata({
  params,
}: {
  params: Promise<{ lang: string }>;
}): Promise<Metadata> {
  const { lang } = await params;
  if (!isSiteLocale(lang)) notFound();
  return buildDownloadMetadata(lang);
}

export default async function LocalizedDownloadPage({
  params,
}: {
  params: Promise<{ lang: string }>;
}) {
  const { lang } = await params;
  if (!isSiteLocale(lang)) notFound();
  return <DownloadPageView locale={lang} />;
}
