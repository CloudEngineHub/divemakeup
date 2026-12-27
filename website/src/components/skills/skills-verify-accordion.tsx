'use client';

import { useState } from 'react';
import Link from 'next/link';
import { AltArrowDownIcon, ArrowRightUpIcon } from '@/components/icons/solar';

interface SkillsVerifyAccordionProps {
  keyId: string;
  releaseSeq: number;
  generatedAtUtc: string;
  expiresAtUtc: string;
  publicKeyHex: string;
  privacyHref: string;
  labels: {
    verifyItem1Title: string;
    verifyItem1Intro: string;
    keyIdLabel: string;
    seqLabel: string;
    generatedLabel: string;
    expiresLabel: string;
    publicKeyLabel: string;
    registryFilesLabel: string;
    verifyItem2Title: string;
    verifyItem2Body: string;
    privacyLinkLabel: string;
  };
}

export function SkillsVerifyAccordion({
  keyId,
  releaseSeq,
  generatedAtUtc,
  expiresAtUtc,
  publicKeyHex,
  privacyHref,
  labels,
}: SkillsVerifyAccordionProps) {
  const [openIdx, setOpenIdx] = useState<number | null>(null);

  const toggle = (idx: number) => {
    setOpenIdx((prev) => (prev === idx ? null : idx));
  };

  return (
    <div className="mt-10 divide-y divide-[#e5e3dd] border-y border-[#e5e3dd] dark:divide-[#2c3037] dark:border-[#2c3037]">
      {/* Item 1: Ed25519 Signature & Static Registry Endpoints */}
      <div className="py-5">
        <button
          type="button"
          onClick={() => toggle(0)}
          aria-expanded={openIdx === 0}
          className="flex w-full items-center justify-between gap-4 py-1 text-left text-[16px] font-semibold text-[#15181d] dark:text-[#ffffff]"
        >
          <span>{labels.verifyItem1Title}</span>
          <AltArrowDownIcon
            size={18}
            className={`shrink-0 text-[#5d636d] transition-transform dark:text-[#969ba5] ${openIdx === 0 ? 'rotate-180' : ''}`}
          />
        </button>

        {openIdx === 0 && (
          <div className="mt-4 space-y-5 pr-2 text-[14.5px] leading-[1.65] text-[#474d57] dark:text-[#b3b8c0]">
            <p>{labels.verifyItem1Intro}</p>

            <dl className="ceramic-card divide-y divide-[#e5e3dd]/70 rounded-2xl px-5 py-1 dark:divide-[#2c3037]">
              <div className="flex flex-col gap-1 py-3 sm:flex-row sm:items-baseline sm:justify-between sm:gap-4">
                <dt className="shrink-0 font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {labels.keyIdLabel}
                </dt>
                <dd className="font-mono text-[13.5px] font-medium text-[#15181d] dark:text-[#ffffff]">
                  {keyId}
                </dd>
              </div>
              <div className="flex flex-col gap-1 py-3 sm:flex-row sm:items-baseline sm:justify-between sm:gap-4">
                <dt className="shrink-0 font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {labels.seqLabel}
                </dt>
                <dd className="font-mono text-[13.5px] font-medium text-[#15181d] tabular-nums dark:text-[#ffffff]">
                  #{releaseSeq}
                </dd>
              </div>
              <div className="flex flex-col gap-1 py-3 sm:flex-row sm:items-baseline sm:justify-between sm:gap-4">
                <dt className="shrink-0 font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {labels.generatedLabel}
                </dt>
                <dd className="font-mono text-[13.5px] font-medium text-[#15181d] tabular-nums dark:text-[#ffffff]">
                  {generatedAtUtc}
                </dd>
              </div>
              <div className="flex flex-col gap-1 py-3 sm:flex-row sm:items-baseline sm:justify-between sm:gap-4">
                <dt className="shrink-0 font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {labels.expiresLabel}
                </dt>
                <dd className="font-mono text-[13.5px] font-medium text-[#15181d] tabular-nums dark:text-[#ffffff]">
                  {expiresAtUtc}
                </dd>
              </div>
              <div className="flex flex-col gap-1 py-3 sm:flex-row sm:items-baseline sm:justify-between sm:gap-4">
                <dt className="shrink-0 font-medium text-[#5d636d] dark:text-[#969ba5]">
                  {labels.publicKeyLabel}
                </dt>
                <dd className="font-mono text-[13.5px] font-medium break-all text-[#0b6b7d] sm:text-right dark:text-[#6ecfdd]">
                  {publicKeyHex}
                </dd>
              </div>
            </dl>

            <div className="flex flex-wrap items-center gap-x-5 gap-y-2 text-[14px]">
              <span className="font-medium text-[#5d636d] dark:text-[#969ba5]">
                {labels.registryFilesLabel}:
              </span>
              <a
                href="/skills/v1/release.json"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 font-mono text-[13.5px] font-medium text-[#15181d] transition hover:text-[#0b6b7d] dark:text-[#ffffff] dark:hover:text-[#6ecfdd]"
              >
                <span>release.json</span>
                <ArrowRightUpIcon size={13} />
              </a>
              <a
                href="/skills/v1/index.json"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 font-mono text-[13.5px] font-medium text-[#15181d] transition hover:text-[#0b6b7d] dark:text-[#ffffff] dark:hover:text-[#6ecfdd]"
              >
                <span>index.json</span>
                <ArrowRightUpIcon size={13} />
              </a>
              <a
                href="/skills/v1/revoked.json"
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 font-mono text-[13.5px] font-medium text-[#15181d] transition hover:text-[#0b6b7d] dark:text-[#ffffff] dark:hover:text-[#6ecfdd]"
              >
                <span>revoked.json</span>
                <ArrowRightUpIcon size={13} />
              </a>
            </div>
          </div>
        )}
      </div>

      {/* Item 2: Read-Only Safety Model & Privacy */}
      <div className="py-5">
        <button
          type="button"
          onClick={() => toggle(1)}
          aria-expanded={openIdx === 1}
          className="flex w-full items-center justify-between gap-4 py-1 text-left text-[16px] font-semibold text-[#15181d] dark:text-[#ffffff]"
        >
          <span>{labels.verifyItem2Title}</span>
          <AltArrowDownIcon
            size={18}
            className={`shrink-0 text-[#5d636d] transition-transform dark:text-[#969ba5] ${openIdx === 1 ? 'rotate-180' : ''}`}
          />
        </button>

        {openIdx === 1 && (
          <div className="mt-3 pr-8 text-[15px] leading-[1.7] text-[#474d57] dark:text-[#b3b8c0]">
            <p>{labels.verifyItem2Body}</p>
            <p className="mt-3">
              <Link
                href={privacyHref}
                className="inline-flex items-center gap-1 font-semibold text-[#0b6b7d] transition hover:underline dark:text-[#6ecfdd]"
              >
                <span>{labels.privacyLinkLabel}</span>
                <ArrowRightUpIcon size={14} />
              </Link>
            </p>
          </div>
        )}
      </div>
    </div>
  );
}
