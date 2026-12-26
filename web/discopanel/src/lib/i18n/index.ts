import { en } from './en';

export type Catalog = typeof en & {
	enumText?: Record<string, { label?: string; desc?: string }>;
};

const catalogs = { en } satisfies Record<string, Partial<Catalog>>;
export type Locale = keyof typeof catalogs;
export const defaultLocale: Locale = 'en';

export function resolveLocale(requested: string): Locale {
	const tag = requested.trim().toLowerCase();
	const supported = Object.keys(catalogs) as Locale[];
	return (
		supported.find((key) => key.toLowerCase() === tag) ??
		supported.find((key) => key === tag.split('-')[0]) ??
		defaultLocale
	);
}

// Module-level labels and components share one language for the entire page load.
export const locale = resolveLocale(import.meta.env.VITE_LOCALE ?? defaultLocale);
export const messages: Catalog = { ...en, ...catalogs[locale] };
