<script setup lang="ts">
import { nextTick, onMounted, watch } from 'vue'
import type { EditorSection } from '../../composables/useHashNavigation'
import GuideBackupSections from './GuideBackupSections.vue'
import GuideConfigSections from './GuideConfigSections.vue'
import GuideOperationsSections from './GuideOperationsSections.vue'
import GuideSetupSections from './GuideSetupSections.vue'
import GuideWebSections from './GuideWebSections.vue'

const props = defineProps<{
  section?: string
}>()

const emit = defineEmits<{
  openEditor: [section: EditorSection]
}>()

const chapters = [
  ['goal', '1. 目標與架構'],
  ['setup', '2. 安裝與首次設定'],
  ['directories', '3. 服務目錄與權限'],
  ['web-ui', '4. 網頁介面與設定編輯器'],
  ['web-security', '5. 遠端存取、反向代理與 2FA'],
  ['storage', '6. 備份目的地與憑證'],
  ['global-config', '7. 全域設定 config.yaml'],
  ['manifest', '8. 服務設定 backup.yaml'],
  ['consistency', '9. 一致性模式與 Actions'],
  ['sources', '10. Bind mount 與 named volume'],
  ['examples', '11. 服務範例'],
  ['backup-and-snapshots', '12. 驗證、備份與快照管理'],
  ['restore-test', '13. 還原與跨主機還原'],
  ['schedule-and-monitor', '14. 自動排程、告警與維護'],
  ['disaster', '15. 災難復原與單檔備份'],
  ['upgrade', '16. 升級、指令變更與解除安裝'],
] as const

const editorTargets: Record<string, EditorSection> = {
  'web-ui': 'overview',
  'global-config': 'global',
  manifest: 'overview',
  consistency: 'actions',
  sources: 'sources',
  examples: 'overview',
}

async function scrollToSection(section: string): Promise<void> {
  await nextTick()
  const target = document.getElementById(section || 'goal')
  target?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}

watch(() => props.section, (section) => scrollToSection(section ?? 'goal'))
onMounted(() => scrollToSection(props.section ?? 'goal'))
</script>

<template>
  <main class="guide-shell">
    <aside class="guide-sidebar">
      <div class="guide-sidebar__heading">
        <p class="eyebrow">DOCUMENTATION</p>
        <h2>部署與維運指南</h2>
      </div>
      <nav aria-label="指南章節">
        <a
          v-for="[id, label] in chapters"
          :key="id"
          :href="`#/guide/${id}`"
          :class="{ active: section === id || (!section && id === 'goal') }"
        >
          {{ label }}
        </a>
      </nav>
    </aside>

    <div class="guide-main">
      <section class="guide-hero">
        <div>
          <p class="eyebrow">GUIDE</p>
          <h1>從部署到災難復原，和設定編輯器放在同一個地方。</h1>
          <p>閱讀規則時直接打開對應表單；編輯設定時也能回到完整背景與風險說明。</p>
        </div>
        <el-button type="primary" size="large" @click="emit('openEditor', 'overview')">
          開始編輯 backup.yaml
        </el-button>
      </section>

      <div class="guide-context-action">
        <span>
          {{ editorTargets[section ?? ''] ? '這個章節有對應的視覺化設定頁。' : '需要建立設定檔？' }}
        </span>
        <el-button
          type="primary"
          text
          @click="emit('openEditor', editorTargets[section ?? ''] ?? 'overview')"
        >
          {{ editorTargets[section ?? ''] ? '前往對應編輯器' : '開啟設定編輯器' }}
        </el-button>
      </div>

      <article class="guide-content">
        <GuideSetupSections />
        <GuideWebSections />
        <GuideConfigSections />
        <GuideBackupSections />
        <GuideOperationsSections />
      </article>
    </div>
  </main>
</template>
