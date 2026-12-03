<template>
  <v-overlay
    :model-value="loading"
    persistent
    content-class="text-center"
    class="align-center justify-center"
  >
    <v-progress-circular
      indeterminate
      size="64"
    ></v-progress-circular>
    <br />
    {{ $t('loading') }}
  </v-overlay>
  <Message />
  <router-view />
</template>

<script lang="ts" setup>
import Message from '@/components/message.vue'
import { inject, ref, Ref, watch } from 'vue'
import { useRoute } from 'vue-router'

const loading:Ref = inject('loading')?? ref(false)

const route = useRoute()
const iconLinks = [...document.querySelectorAll<HTMLLinkElement>('link[rel="icon"], link[rel="apple-touch-icon"]')]
const iconURLs = iconLinks.map(link => link.href)
const blankIcon = 'data:image/svg+xml,%3Csvg xmlns="http://www.w3.org/2000/svg"/%3E'
watch(() => route.path, path => {
  const isLogin = path === '/login'
  document.title = isLogin ? document.location.hostname : `NovaPanel ${document.location.hostname}`
  iconLinks.forEach((link, index) => { link.href = isLogin ? blankIcon : iconURLs[index] })
}, { immediate: true })
</script>

<style>
.v-overlay .v-list-item,
.v-field__input {
  direction: ltr;
}
</style>
