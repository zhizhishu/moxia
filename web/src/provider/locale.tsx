'use client';

import { useEffect, useState, type ReactNode } from 'react';
import { NextIntlClientProvider } from 'next-intl';
import { normalizeLocale, useSettingStore, type Locale } from '@/stores/setting';

import zh_hansMessages from '../../public/locale/zh_hans.json';
import zh_hantMessages from '../../public/locale/zh_hant.json';
import enMessages from '../../public/locale/en.json';

const messages: Record<Locale, typeof zh_hansMessages> = {
    zh_hans: zh_hansMessages,
    zh_hant: zh_hantMessages,
    en: enMessages,
};

const intlLocales: Record<Locale, string> = {
    zh_hans: 'zh-Hans',
    zh_hant: 'zh-Hant',
    en: 'en',
};

export function LocaleProvider({ children }: { children: ReactNode }) {
    const { locale } = useSettingStore();
    const [currentLocale, setCurrentLocale] = useState<Locale>(() => normalizeLocale(locale));
    const [timeZone, setTimeZone] = useState('UTC');

    useEffect(() => {
        setCurrentLocale(normalizeLocale(locale));
    }, [locale]);

    useEffect(() => {
        setTimeZone(Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
    }, []);

    // 持久化里可能是坏值（null / 别的语言 / 手改 JSON）：provider 也只消费归一化后的值。
    const active = normalizeLocale(currentLocale);
    return (
        <NextIntlClientProvider
            locale={intlLocales[active]}
            messages={messages[active]}
            timeZone={timeZone}
        >
            {children}
        </NextIntlClientProvider>
    );
}
