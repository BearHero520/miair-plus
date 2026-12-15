<template>
 <div class="compact-home dashboard-stage">
  <div class="workspace-heading">
   <div><h1>总览</h1></div>
   <n-button secondary :loading="loading" aria-label="刷新总览" @click="refresh"><template #icon><n-icon><RefreshOutline/></n-icon></template>刷新</n-button>
  </div>
  <n-alert v-if="error" type="warning" class="status-error">{{error}}</n-alert>

  <section class="stage-hero" :class="{playing:!!activeSpeaker,glass:!activeSpeaker}" aria-label="播放状态">
   <div class="stage-emblem" aria-hidden="true">
    <div class="stage-ring" :class="{live:!!activeSpeaker}">
     <i></i><i></i><i></i><i></i><i></i>
    </div>
   </div>
   <div class="stage-meta">
    <span class="stage-kicker"><b></b>{{heroKicker}}</span>
    <h2>{{heroTitle}}</h2>
    <p class="stage-sub">{{heroSub}}</p>
   </div>
   <router-link v-if="rooms.length" to="/devices" class="stage-cta">管理音箱 →</router-link>
   <router-link v-else to="/account" class="stage-cta">{{system?.has_account?'选择音箱 →':'连接账号 →'}}</router-link>
  </section>

  <section class="stage-chips" aria-label="连接状态">
   <span class="glass stage-chip"><span class="stage-dot" :class="{live:connected&&state?.dlna_running}"></span>投送服务 <strong>{{!connected?'连接中':state?.dlna_running?'运行中':'等待配置'}}</strong></span>
   <router-link to="/devices" class="glass stage-chip">已启用音箱 <strong>{{connected?rooms.length:'—'}} 台</strong></router-link>
   <router-link to="/account" class="glass stage-chip">小米账号 <strong>{{!system?'读取中':system.logged_in?'已连接':'未连接'}}</strong></router-link>
   <span class="glass stage-chip">NAS <strong>{{system?.hostname||'—'}}</strong><template v-if="system?.ffmpeg_available"> · 音频组件已就绪</template></span>
  </section>

  <section v-if="rooms.length" class="stage-rooms" aria-label="我的音箱">
   <div class="section-heading"><h2>我的音箱</h2><span class="stage-count">{{rooms.length}} 台已启用</span></div>
   <div class="stage-grid">
    <router-link v-for="speaker in rooms" :key="speaker.did" to="/devices" class="glass stage-card" :class="{active:isPlaying(speaker)}">
     <div class="stage-card-top">
      <span class="tile-icon"><n-icon :size="20"><MusicalNotesOutline v-if="isPlaying(speaker)"/><VolumeHighOutline v-else/></n-icon></span>
      <span v-if="isPlaying(speaker)" class="stage-eq" aria-hidden="true"><i></i><i></i><i></i><i></i></span>
      <span v-else class="status-pill">{{!connected?'连接中断':'待投送'}}</span>
     </div>
     <div class="stage-card-body">
      <h3>{{speaker.dlna_name}}</h3>
      <p class="stage-track">{{trackLine(speaker)}}</p>
     </div>
     <div class="stage-card-foot">
      <span>{{isPlaying(speaker)?protocolLabel(speaker):'DLNA / AirPlay'}}</span>
      <span>{{!connected?'连接中断':isPlaying(speaker)?'播放中':'已就绪'}}</span>
     </div>
    </router-link>
   </div>
  </section>
 </div>
</template>
<script setup lang="ts">
import {computed,onMounted,onUnmounted,ref} from 'vue'
import {NAlert,NButton,NIcon} from 'naive-ui'
import {RefreshOutline,VolumeHighOutline,MusicalNotesOutline} from '@vicons/ionicons5'
import {useWebSocket,type StatusMessage} from '@/composables/useWebSocket'
import {fetchStatus,type SystemStatus} from '@/api/system'
type RoomSpeaker=StatusMessage['speakers'][number]
const {connected,status:state}=useWebSocket()
const system=ref<SystemStatus|null>(null),loading=ref(false),error=ref('')
const rooms=computed(()=>state.value?.speakers.filter(s=>s.enabled)||[])
const isPlaying=(s:RoomSpeaker)=>connected.value&&(s.transport_state==='PLAYING'||s.airplay_active||!!s.now_playing?.playing)
const activeSpeaker=computed(()=>rooms.value.find(isPlaying)||null)
const protocolLabel=(s:RoomSpeaker)=>{
 if(s.now_playing?.client)return s.now_playing.client
 if(s.airplay_active||s.now_playing?.source==='airplay')return 'AirPlay'
 if(s.now_playing?.source==='dlna')return 'DLNA'
 return 'DLNA / AirPlay'
}
const trackLine=(s:RoomSpeaker)=>{
 if(!isPlaying(s))return s.now_playing?.title||'等待投送'
 const title=s.now_playing?.title||'正在播放'
 return s.now_playing?.artist?`${title} · ${s.now_playing.artist}`:title
}
const heroKicker=computed(()=>{
 if(!connected.value)return '连接状态'
 if(activeSpeaker.value)return `正在播放 · ${protocolLabel(activeSpeaker.value)}`
 return rooms.value.length?'待机就绪':'尚未启用音箱'
})
const heroTitle=computed(()=>{
 if(!connected.value)return '正在连接投送服务'
 if(activeSpeaker.value)return activeSpeaker.value.now_playing?.title||'正在播放音频'
 return rooms.value.length?'家里的音箱，随时可投送':'还没有启用音箱'
})
const heroSub=computed(()=>{
 if(!connected.value)return '等待实时状态恢复，请确认服务在线。'
 if(activeSpeaker.value){
  const artist=activeSpeaker.value.now_playing?.artist
  return artist?`${artist} · ${activeSpeaker.value.dlna_name}`:activeSpeaker.value.dlna_name
 }
 return rooms.value.length?'在音乐 App 中选择 DLNA 或 AirPlay 即可投送。':'连接小米账号后，选择要接收投送的音箱。'
})
async function refresh(){if(loading.value)return;loading.value=true;try{system.value=await fetchStatus();error.value=''}catch{error.value='读取状态失败，请检查服务连接。'}finally{loading.value=false}}
let timer:ReturnType<typeof setInterval>
onMounted(()=>{refresh();timer=setInterval(refresh,15000)})
onUnmounted(()=>clearInterval(timer))
</script>
