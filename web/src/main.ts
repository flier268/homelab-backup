import { createApp } from 'vue'
import ElementPlus from 'element-plus'
import 'element-plus/dist/index.css'
import { onRemediation } from './api/client'
import App from './App.vue'
import { remediationOf, showRemediation } from './domain/permissions'
import './styles.css'

// A refused request that says how to fix it always shows the fix.
onRemediation((error) => {
  const fix = remediationOf(error)
  if (fix) void showRemediation(error.message, fix)
})

createApp(App).use(ElementPlus).mount('#app')
