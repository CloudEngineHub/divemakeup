import type { Metadata } from 'next';
import { DownloadPageView } from '@/components/download/download-page-view';
import { buildDownloadMetadata } from '@/lib/compliance-metadata';

export const metadata: Metadata = buildDownloadMetadata('en');

export default function DownloadPage() {
  return <DownloadPageView locale="en" />;
}
