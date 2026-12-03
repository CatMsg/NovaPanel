import { describe, expect, it } from 'vitest'
import en from './en'
import fa from './fa'
import ru from './ru'
import vi from './vi'
import zhcn from './zhcn'
import zhtw from './zhtw'

const locales = { en, fa, ru, vi, zhHans: zhcn, zhHant: zhtw }
const requiredKeys = ['resetRecalculate', 'resetRecalculatePending'] as const

describe('client monthly reset translations', () => {
  it('provides schedule-repair guidance in every locale', () => {
    for (const [locale, messages] of Object.entries(locales)) {
      for (const key of requiredKeys) {
        expect((messages as any).client[key], `${locale}.client.${key}`).toBeTruthy()
      }
    }
  })
})
