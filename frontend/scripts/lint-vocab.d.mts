export interface VocabViolation { line: number; label: string; text: string }
export const FORBIDDEN: { re: RegExp; label: string }[]
export function extract(source: string): { strings: { text: string; line: number }[]; code: string }
export function findViolations(source: string): VocabViolation[]
export function findTextViolations(text: string): VocabViolation[]
