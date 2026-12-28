'use client';

import { useState } from 'react';
import { SearchableSelect } from '@/components/ui/searchable-select';

type HistoryOption = { id: number; name: string };

export function LogHistoryIDPicker({ value, choices, label, hint, className, onChange }: {
    value?: number; choices: HistoryOption[]; label: string; hint: string; className: string;
    onChange: (id?: number) => void;
}) {
    const [query, setQuery] = useState('');
    const text = query.trim();
    const options = [
        { value: '', label },
        ...choices.map(({ id, name }) => ({ value: String(id), label: name + ' (#' + id + ')' })),
    ];
    // A history filter does not depend on membership in the current catalogue.
    for (const id of [value, /^[1-9]\d*$/.test(text) ? Number(text) : undefined]) {
        if (id && Number.isSafeInteger(id) && !options.some((x) => x.value === String(id))) {
            options.push({ value: String(id), label: '#' + id });
        }
    }
    return <SearchableSelect ariaLabel={label} value={value ? String(value) : ''}
        onValueChange={(v) => onChange(v ? Number(v) : undefined)} options={options}
        searchQuery={query} onSearchQueryChange={setQuery} searchPlaceholder={hint}
        placeholder={label} className={className} contentClassName="md:min-w-56" />;
}
