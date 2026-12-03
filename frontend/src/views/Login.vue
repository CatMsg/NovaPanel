<template>
  <v-container fluid class="login-page">
    <v-card class="login-card" rounded="xl" variant="flat">
      <v-form @submit.prevent="login" ref="form" class="login-form">
        <v-alert
          v-if="credentialChangeRequired"
          type="warning"
          variant="tonal"
          density="compact"
        >
          {{ $t('admin.defaultCredentialRequired') }}
        </v-alert>
        <v-alert
          v-if="validationMessage"
          type="error"
          variant="tonal"
          density="compact"
        >
          {{ validationMessage }}
        </v-alert>
        <v-text-field
          v-model="username"
          :label="$t('login.username')"
          :rules="usernameRules"
          autocomplete="username"
          required
          :readonly="credentialChangeRequired"
        />
        <v-text-field
          v-model="password"
          :label="credentialChangeRequired ? $t('admin.oldPass') : $t('login.password')"
          :rules="passwordRules"
          type="password"
          autocomplete="current-password"
          required
        />
        <template v-if="credentialChangeRequired">
          <v-text-field
            v-model="newUsername"
            :label="$t('admin.newUname')"
            autocomplete="username"
            required
            @update:modelValue="validationMessage = ''"
          />
          <v-text-field
            v-model="newPassword"
            :label="$t('admin.newPass')"
            type="password"
            autocomplete="new-password"
            required
            @update:modelValue="validationMessage = ''"
          />
          <v-text-field
            v-model="confirmPassword"
            :label="$t('admin.confirmNewPass')"
            type="password"
            autocomplete="new-password"
            required
            @update:modelValue="validationMessage = ''"
          />
        </template>
        <v-btn
          :loading="loading"
          type="submit"
          color="primary"
          block
          class="login-submit"
          :text="credentialChangeRequired ? $t('admin.changeCred') : $t('actions.submit')"
        />
        <v-btn
          v-if="credentialChangeRequired"
          :disabled="loading"
          variant="text"
          block
          @click="logoutLimitedSession"
        >
          {{ $t('menu.logout') }}
        </v-btn>
      </v-form>

      <footer class="login-options">
        <v-select
          class="login-language"
          density="compact"
          hide-details
          variant="outlined"
          :items="languages"
          v-model="$i18n.locale"
          @update:modelValue="changeLocale"
        />
        <v-menu>
          <template #activator="{ props }">
            <v-btn
              icon
              v-bind="props"
              variant="text"
              :aria-label="$t('menu.theme')"
            >
              <v-icon>mdi-theme-light-dark</v-icon>
            </v-btn>
          </template>
          <v-list>
            <v-list-item
              v-for="th in themes"
              :key="th.value"
              :prepend-icon="th.icon"
              :active="isActiveTheme(th.value)"
              @click="changeTheme(th.value)"
            >
              <v-list-item-title>{{ $t(`theme.${th.value}`) }}</v-list-item-title>
            </v-list-item>
          </v-list>
        </v-menu>
      </footer>
    </v-card>
  </v-container>
</template>

<script lang="ts" setup>
import { onMounted, ref } from 'vue'
import { useLocale, useTheme } from 'vuetify'
import { i18n, languages } from '@/locales'
import { useRouter } from 'vue-router'
import HttpUtil from '@/plugins/httputil'
import api from '@/plugins/api'

const theme = useTheme()
const locale = useLocale()
const router = useRouter()

const themes = [
  { value: 'light', icon: 'mdi-white-balance-sunny' },
  { value: 'dark', icon: 'mdi-moon-waning-crescent' },
  { value: 'system', icon: 'mdi-laptop' },
]

const username = ref('')
const usernameRules = [
  (value: string) => value?.length > 0 || i18n.global.t('login.unRules'),
]

const password = ref('')
const passwordRules = [
  (value: string) => value?.length > 0 || i18n.global.t('login.pwRules'),
]

const loading = ref(false)
const credentialChangeRequired = ref(false)
const credentialUserId = ref<number | null>(null)
const newUsername = ref('')
const newPassword = ref('')
const confirmPassword = ref('')
const validationMessage = ref('')

const applyCredentialStatus = (status: any) => {
  if (status?.required !== true) return
  credentialChangeRequired.value = true
  const userId = Number(status.userId)
  credentialUserId.value = Number.isSafeInteger(userId) && userId > 0 ? userId : null
  username.value = String(status.username ?? username.value)
  newUsername.value = username.value
}

onMounted(async () => {
  try {
    const response = await api.get('api/checkLogin')
    if (response.data?.success) applyCredentialStatus(response.data.obj)
  } catch {
    // An unauthenticated visit to the login page is expected.
  }
})

const login = async () => {
  validationMessage.value = ''
  if (username.value === '' || password.value === '') {
    if (credentialChangeRequired.value) {
      validationMessage.value = password.value === '' ? i18n.global.t('login.pwRules') : i18n.global.t('login.unRules')
    }
    return
  }
  loading.value = true
  if (credentialChangeRequired.value) {
    if (!credentialUserId.value) {
      validationMessage.value = i18n.global.t('admin.defaultCredentialRequired')
      loading.value = false
      return
    }
    if (newUsername.value.trim() === '') {
      validationMessage.value = i18n.global.t('login.unRules')
      loading.value = false
      return
    }
    if ([...newPassword.value].length < 15) {
      validationMessage.value = i18n.global.t('admin.newPassMinLength')
      loading.value = false
      return
    }
    if (newPassword.value !== confirmPassword.value) {
      validationMessage.value = i18n.global.t('admin.newPassMismatch')
      loading.value = false
      return
    }
    const changed = await HttpUtil.post('api/changePass', {
      id: credentialUserId.value,
      oldPass: password.value,
      newUsername: newUsername.value,
      newPass: newPassword.value,
    })
    if (changed.success) {
      await HttpUtil.post('api/logout', {})
      credentialChangeRequired.value = false
      credentialUserId.value = null
      username.value = newUsername.value
      password.value = ''
      newPassword.value = ''
      confirmPassword.value = ''
      newUsername.value = ''
      validationMessage.value = ''
    }
    loading.value = false
    return
  }
  const response = await HttpUtil.post('api/login', { user: username.value, pass: password.value })
  if (response.success) {
    if (response.obj?.required === true) {
      applyCredentialStatus(response.obj)
      loading.value = false
      return
    }
    setTimeout(() => {
      loading.value = false
      router.push('/')
    }, 500)
  } else {
    loading.value = false
  }
}

const logoutLimitedSession = async () => {
  loading.value = true
  await HttpUtil.post('api/logout', {})
  credentialChangeRequired.value = false
  credentialUserId.value = null
  username.value = ''
  password.value = ''
  newUsername.value = ''
  newPassword.value = ''
  confirmPassword.value = ''
  validationMessage.value = ''
  loading.value = false
}

const changeLocale = (value: string | null) => {
  locale.current.value = value ?? 'zhHans'
  localStorage.setItem('locale', locale.current.value)
}

const changeTheme = (value: string) => {
  theme.change(value)
  localStorage.setItem('theme', value)
}

const isActiveTheme = (value: string) => (localStorage.getItem('theme') ?? 'system') === value
</script>

<style scoped lang="scss">
.login-page {
  display: grid;
  min-height: calc(100vh - 72px);
  place-items: center;
  padding: 24px 16px;
}

.login-card {
  width: min(100%, 400px);
  padding: 28px;
  border: 1px solid rgba(125, 211, 252, 0.14);
  background: var(--np-surface-strong);
  box-shadow: 0 20px 60px rgba(15, 23, 42, 0.1);
}

.login-form {
  display: grid;
  gap: 8px;
}

.login-submit {
  min-height: 46px;
  margin-top: 4px;
  border-radius: 12px;
  text-transform: none;
}

.login-options {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 20px;
}

.login-language {
  width: 148px;
}

@media (max-width: 480px) {
  .login-card {
    padding: 22px;
  }
}
</style>
