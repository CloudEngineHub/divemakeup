import { notFound } from 'next/navigation';
import { isSiteLocale, type SiteLocale } from '@/lib/site-locales';
import { getHomeCopy } from '@/lib/home-i18n';
import { getDiveCopy } from '@/lib/dive-copy';
import { THEATER } from '@/lib/dive-scenarios';
import { DiveHome } from '@/components/home/dive-home';

const MCP_CONSENT_NOTE: Record<SiteLocale, string> = {
  en: 'Add "--accept-execution-consent" to args only after reviewing controlled execution and OS approval requirements.',
  zh: '请先了解受控执行与系统独立审批机制后，再手动向 args 追加 "--accept-execution-consent"。',
  'zh-tw': '請先了解受控執行與系統獨立核准機制後，再手動於 args 加入 "--accept-execution-consent"。',
  ja: '制御付き実行と OS 承認の要件を確認したうえで、args に "--accept-execution-consent" を手動で追加してください。',
  ko: '제어된 실행 및 OS 승인 요구 사항을 확인한 뒤에만 args에 "--accept-execution-consent"를 직접 추가하세요.',
  de: 'Fügen Sie "--accept-execution-consent" erst nach Prüfung der gesteuerten Ausführung und OS-Freigaben manuell zu args hinzu.',
  es: 'Añade "--accept-execution-consent" a args solo tras revisar la ejecución controlada y los requisitos de aprobación del sistema.',
  fr: 'Ajoutez "--accept-execution-consent" à args uniquement après avoir vérifié l’exécution contrôlée et les règles d’approbation du système.',
};

export default async function HomePage({
  params,
}: {
  params: Promise<{ lang: string }>;
}) {
  const { lang } = await params;
  if (!isSiteLocale(lang)) notFound();
  const home = getHomeCopy(lang);

  return (
    <DiveHome
      locale={lang}
      dive={getDiveCopy(lang)}
      theater={THEATER[lang]}
      shared={{
        liveBarStop: home.interactive.liveBarStop,
        approvalCard: home.interactive.approvalCard,
        ecosystemLabel: home.ecosystemLabel,
        mcpConsentNote: MCP_CONSENT_NOTE[lang],
        compare: home.compare,
        downloads: home.downloads,
        faq: home.faq,
      }}
    />
  );
}
