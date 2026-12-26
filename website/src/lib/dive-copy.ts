import type { SiteLocale } from './site-locales';
import type { DiveCopy } from './dive-copy-types';
import { DIVE_COPY_A } from './dive-copy-a';
import { DIVE_COPY_B } from './dive-copy-b';

const DIVE_COPY: Record<SiteLocale, DiveCopy> = { ...DIVE_COPY_A, ...DIVE_COPY_B };

export function getDiveCopy(locale: SiteLocale): DiveCopy {
  return DIVE_COPY[locale];
}
