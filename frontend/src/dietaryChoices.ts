// The chips on the "Allergies and diets" sheet (G30, panel B item 2).
// `value` is the string stored by PATCH /api/preferences. Every allergen value
// is a key of allergenSynonyms in handlers_swap.go, so a chip matches all of
// its synonyms in the swap filter (pinned by a Go test that reads this file).

export interface DietaryChoice {
  label: string
  value: string
}

export const ALLERGEN_CHOICES: DietaryChoice[] = [
  { label: 'Peanuts', value: 'peanut' },
  { label: 'Tree nuts', value: 'tree nut' },
  { label: 'Milk', value: 'milk' },
  { label: 'Eggs', value: 'egg' },
  { label: 'Gluten', value: 'gluten' },
  { label: 'Soy', value: 'soy' },
  { label: 'Fish', value: 'fish' },
  { label: 'Shellfish', value: 'shellfish' },
  { label: 'Sesame', value: 'sesame' },
]

export const DIET_CHOICES: DietaryChoice[] = [
  { label: 'Vegetarian', value: 'vegetarian' },
  { label: 'Vegan', value: 'vegan' },
  { label: 'Halal', value: 'halal' },
  { label: 'Kosher', value: 'kosher' },
]
