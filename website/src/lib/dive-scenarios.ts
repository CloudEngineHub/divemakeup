import type { SiteLocale } from './site-locales';

/*
 * Scripted scenes for the homepage theater. All names and data are made up. `ui` holds the words
 * shown inside the mock app of each scene, in the order the scene's component reads them.
 */
export interface Scene {
  chip: string;
  said: string;
  steps: string[];
  result: string;
  ui: string[];
}

export interface TheaterCopy {
  title: string;
  sub: string;
  note: string;
  replay: string;
  idle: string;
  listening: string;
  thinking: string;
  step: string; // "{n}" is the step number
  waiting: string;
  allow: string;
  deny: string;
  denied: string;
  /** Order: email, video, booking, calendar, files, settings (guide only), delete. */
  scenes: [Scene, Scene, Scene, Scene, Scene, Scene, Scene];
}

export const THEATER: Record<SiteLocale, TheaterCopy> = {
  zh: {
    title: '这些话，你都可以直接说',
    sub: '点一句，看它在屏幕上怎么做。',
    note: '网页上的演示脚本，人名和数据都是虚构的，不会调用任何模型。',
    replay: '再看一次', idle: '说一句话，让我来做', listening: '正在听…', thinking: '正在想…', step: '第 {n} 步',
    waiting: '等你确认', allow: '允许这一次', deny: '拒绝', denied: '已取消，什么都没有改动。',
    scenes: [
      { chip: '回一封邮件', said: '帮我回陈静：周二上午 10 点可以', steps: ['打开陈静的邮件', '点击“回复”', '写好回信'], result: '草稿写好了，发不发你决定。', ui: ['邮件', '收件箱', '陈静', '周二方便吗？', '周二上午 10 点过来可以吗？', '市图书馆', '你预约的书到了', '回复', '周二上午 10 点可以，到时见！', '发送'] },
      { chip: '找个视频看', said: '找一个龟背竹换盆的视频', steps: ['打开浏览器', '搜索“龟背竹换盆”', '点开第一个视频'], result: '已经开始播放了。', ui: ['浏览器', '龟背竹 换盆', '龟背竹换盆全过程', '新手养护指南', '什么时候该换盆', '正在播放'] },
      { chip: '预约理疗', said: '帮我约周四下午 3 点半的理疗', steps: ['选周四 15:30', '填好姓名和电话', '付款前先问你'], result: '定金已支付，预约成功。', ui: ['浏览器', '康复理疗预约', '周四', '周五', '周六', '姓名', '林夏', '电话', '138 0000 1234', '支付定金 ¥50', '要支付 ¥50 定金吗？'] },
      { chip: '记到日历', said: '把周四 3 点半的理疗记到日历', steps: ['打开日历', '点周四那一格', '写上标题和时间'], result: '日程已经添加。', ui: ['日历', '2026 年 12 月', '一', '二', '三', '四', '五', '理疗 15:30', '周会', '取快递'] },
      { chip: '整理发票', said: '把下载里的发票归到一个文件夹', steps: ['新建“2026 报销”', '选中 3 张发票', '移进文件夹'], result: '3 张发票归好了。', ui: ['下载', '2026 报销', '高铁票.pdf', '住宿发票.pdf', '餐饮小票.jpg', '旅行合影.jpg', '安装包.dmg'] },
      { chip: '教我调字号', said: '屏幕上的字太小了，怎么调大？', steps: ['先点左侧“显示”', '找到“文字大小”', '往右拖这个滑块'], result: '位置圈出来了，你来拖。', ui: ['系统设置', '通用', '显示', '声音', '网络', '文字大小', '小', '大', '这是一段示例文字'] },
      { chip: '清理旧截图', said: '把下载里的旧截图删掉', steps: ['找到旧截图', '选中 8 张', '删除前先问你'], result: '8 张截图已移到回收站。', ui: ['下载', '截图', '要删除 8 张截图吗？'] },
    ],
  },
  'zh-tw': {
    title: '這些話，你都可以直接說',
    sub: '點一句，看它在畫面上怎麼做。',
    note: '網頁上的示範腳本，人名與資料皆為虛構，不會呼叫任何模型。',
    replay: '再看一次', idle: '說一句話，讓我來做', listening: '正在聽…', thinking: '正在想…', step: '第 {n} 步',
    waiting: '等你確認', allow: '允許這一次', deny: '拒絕', denied: '已取消，什麼都沒有改動。',
    scenes: [
      { chip: '回一封郵件', said: '幫我回陳靜：週二上午 10 點可以', steps: ['打開陳靜的郵件', '點「回覆」', '寫好回信'], result: '草稿寫好了，要不要寄由你決定。', ui: ['郵件', '收件匣', '陳靜', '週二方便嗎？', '週二上午 10 點過來可以嗎？', '市立圖書館', '你預約的書到了', '回覆', '週二上午 10 點可以，到時見！', '傳送'] },
      { chip: '找影片看', said: '找一支龜背芋換盆的影片', steps: ['打開瀏覽器', '搜尋「龜背芋換盆」', '點開第一支影片'], result: '已經開始播放了。', ui: ['瀏覽器', '龜背芋 換盆', '龜背芋換盆全過程', '新手照護指南', '什麼時候該換盆', '播放中'] },
      { chip: '預約物理治療', said: '幫我約週四下午 3 點半的物理治療', steps: ['選週四 15:30', '填好姓名和電話', '付款前先問你'], result: '訂金已付款，預約成功。', ui: ['瀏覽器', '物理治療預約', '週四', '週五', '週六', '姓名', '林夏', '電話', '0912 000 123', '支付訂金 NT$200', '要支付 NT$200 訂金嗎？'] },
      { chip: '記到行事曆', said: '把週四 3 點半的治療記到行事曆', steps: ['打開行事曆', '點週四那一格', '寫上標題和時間'], result: '行程已經新增。', ui: ['行事曆', '2026 年 12 月', '一', '二', '三', '四', '五', '治療 15:30', '週會', '取包裹'] },
      { chip: '整理發票', said: '把下載裡的發票收進一個資料夾', steps: ['新增「2026 報帳」', '選取 3 張發票', '移進資料夾'], result: '3 張發票整理好了。', ui: ['下載', '2026 報帳', '高鐵票.pdf', '住宿發票.pdf', '餐飲收據.jpg', '旅行合照.jpg', '安裝檔.dmg'] },
      { chip: '教我調字級', said: '畫面上的字太小，怎麼調大？', steps: ['先點左側「顯示器」', '找到「文字大小」', '往右拖這個滑桿'], result: '位置圈出來了，換你拖。', ui: ['系統設定', '一般', '顯示器', '聲音', '網路', '文字大小', '小', '大', '這是一段示例文字'] },
      { chip: '清理舊截圖', said: '把下載裡的舊截圖刪掉', steps: ['找到舊截圖', '選取 8 張', '刪除前先問你'], result: '8 張截圖已移到資源回收筒。', ui: ['下載', '截圖', '要刪除 8 張截圖嗎？'] },
    ],
  },
  en: {
    title: 'You can just say these',
    sub: 'Pick a request and watch it happen on screen.',
    note: 'A scripted demo with made-up names and data. No model is called.',
    replay: 'Replay', idle: 'Say something, I will do it', listening: 'Listening…', thinking: 'Thinking…', step: 'Step {n}',
    waiting: 'Waiting for you', allow: 'Allow once', deny: 'Deny', denied: 'Cancelled. Nothing was changed.',
    scenes: [
      { chip: 'Answer an email', said: 'Tell Grace that Tuesday at 10 works', steps: ['Open Grace’s email', 'Click Reply', 'Write the answer'], result: 'Draft ready. Sending is up to you.', ui: ['Mail', 'Inbox', 'Grace Hill', 'Is Tuesday OK?', 'Could you come on Tuesday at 10?', 'City Library', 'Your hold is ready', 'Reply', 'Tuesday at 10 works. See you then!', 'Send'] },
      { chip: 'Find a video', said: 'Find a video on repotting a monstera', steps: ['Open the browser', 'Search for it', 'Open the first video'], result: 'It is playing now.', ui: ['Browser', 'repot monstera', 'Repotting a monstera, start to finish', 'Care guide for beginners', 'When to repot', 'Now playing'] },
      { chip: 'Book a visit', said: 'Book physio for Thursday at 3:30', steps: ['Pick Thursday 3:30', 'Fill in name and phone', 'Ask before paying'], result: 'Deposit paid. Booking confirmed.', ui: ['Browser', 'Physiotherapy booking', 'Thu', 'Fri', 'Sat', 'Name', 'Sam Carter', 'Phone', '020 7946 0000', 'Pay £10 deposit', 'Pay the £10 deposit?'] },
      { chip: 'Add to calendar', said: 'Put Thursday’s 3:30 physio in my calendar', steps: ['Open the calendar', 'Click Thursday', 'Type the title and time'], result: 'Event added.', ui: ['Calendar', 'December 2026', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Physio 15:30', 'Team sync', 'Pick up parcel'] },
      { chip: 'Sort receipts', said: 'Put the receipts in Downloads into one folder', steps: ['Create “Expenses 2026”', 'Select 3 receipts', 'Move them in'], result: '3 receipts filed.', ui: ['Downloads', 'Expenses 2026', 'train.pdf', 'hotel.pdf', 'dinner.jpg', 'holiday.jpg', 'setup.dmg'] },
      { chip: 'Show me a setting', said: 'The text is too small. How do I make it bigger?', steps: ['Click Display on the left', 'Find Text size', 'Drag this slider right'], result: 'Circled it. You drag it.', ui: ['System Settings', 'General', 'Display', 'Sound', 'Network', 'Text size', 'Small', 'Large', 'This is sample text'] },
      { chip: 'Clean up', said: 'Delete the old screenshots in Downloads', steps: ['Find old screenshots', 'Select 8', 'Ask before deleting'], result: 'Moved 8 screenshots to the Trash.', ui: ['Downloads', 'Screenshot', 'Delete 8 screenshots?'] },
    ],
  },
  ja: {
    title: 'こんなふうに話しかけるだけ',
    sub: '文を選ぶと、画面上の動きが見られます。',
    note: 'ブラウザ内のデモ台本です。人名やデータは架空で、モデルは呼び出しません。',
    replay: 'もう一度', idle: 'ひとことどうぞ、やっておきます', listening: '聞いています…', thinking: '考えています…', step: 'ステップ {n}',
    waiting: '確認待ち', allow: '今回だけ許可', deny: '拒否', denied: 'キャンセルしました。何も変更していません。',
    scenes: [
      { chip: 'メールに返信', said: '佐藤さんに「火曜 10 時で大丈夫」と返して', steps: ['佐藤さんのメールを開く', '「返信」を押す', '返事を書く'], result: '下書きができました。送るかはあなた次第です。', ui: ['メール', '受信箱', '佐藤 葵', '火曜は空いていますか？', '火曜の 10 時に来られますか？', '市立図書館', '予約の本が届きました', '返信', '火曜 10 時で大丈夫です。よろしくお願いします！', '送信'] },
      { chip: '動画を探す', said: 'モンステラの植え替え動画を探して', steps: ['ブラウザを開く', '検索する', '最初の動画を開く'], result: '再生を始めました。', ui: ['ブラウザ', 'モンステラ 植え替え', 'モンステラ植え替えの全手順', '初心者向けの育て方', '植え替えの時期', '再生中'] },
      { chip: '予約する', said: '木曜 15:30 の理学療法を予約して', steps: ['木曜 15:30 を選ぶ', '名前と電話を入力', '支払う前に確認'], result: '予約金を支払い、予約できました。', ui: ['ブラウザ', 'リハビリ予約', '木', '金', '土', 'お名前', '田中 陽', '電話番号', '090-0000-1234', '予約金 ¥500 を支払う', '予約金 ¥500 を支払いますか？'] },
      { chip: 'カレンダーに追加', said: '木曜 15:30 の予約をカレンダーに入れて', steps: ['カレンダーを開く', '木曜の欄を押す', 'タイトルと時刻を入力'], result: '予定を追加しました。', ui: ['カレンダー', '2026年12月', '月', '火', '水', '木', '金', '療法 15:30', '定例', '荷物受取'] },
      { chip: '領収書を整理', said: 'ダウンロードの領収書をフォルダーにまとめて', steps: ['「2026 経費」を作る', '領収書 3 件を選ぶ', 'フォルダーへ移動'], result: '3 件を整理しました。', ui: ['ダウンロード', '2026 経費', '新幹線.pdf', '宿泊.pdf', '会食.jpg', '旅行写真.jpg', 'インストーラ.dmg'] },
      { chip: '設定の場所を教えて', said: '文字が小さいです。どう大きくしますか？', steps: ['左の「ディスプレイ」を押す', '「文字サイズ」を探す', 'このスライダーを右へ'], result: '丸で示しました。動かすのはあなたです。', ui: ['システム設定', '一般', 'ディスプレイ', 'サウンド', 'ネットワーク', '文字サイズ', '小', '大', 'これはサンプルの文章です'] },
      { chip: 'スクショを削除', said: '古いスクリーンショットを削除して', steps: ['古い画像を探す', '8 件を選ぶ', '削除前に確認'], result: '8 件をゴミ箱に移しました。', ui: ['ダウンロード', 'スクショ', 'スクリーンショット 8 件を削除しますか？'] },
    ],
  },
  de: {
    title: 'Das kannst du einfach sagen',
    sub: 'Wähle eine Bitte und sieh zu, wie sie erledigt wird.',
    note: 'Vorgefertigte Demo mit erfundenen Namen und Daten. Es wird kein Modell aufgerufen.',
    replay: 'Nochmal', idle: 'Sag etwas, ich erledige es', listening: 'Ich höre zu…', thinking: 'Denke nach…', step: 'Schritt {n}',
    waiting: 'Wartet auf dich', allow: 'Einmal erlauben', deny: 'Ablehnen', denied: 'Abgebrochen. Nichts wurde geändert.',
    scenes: [
      { chip: 'Mail beantworten', said: 'Sag Lena, dass Dienstag um 10 passt', steps: ['Lenas Mail öffnen', 'Auf Antworten klicken', 'Antwort schreiben'], result: 'Entwurf fertig. Senden entscheidest du.', ui: ['Mail', 'Eingang', 'Lena Vogel', 'Passt Dienstag?', 'Kannst du Dienstag um 10 kommen?', 'Stadtbücherei', 'Dein Buch ist da', 'Antworten', 'Dienstag um 10 passt. Bis dann!', 'Senden'] },
      { chip: 'Video finden', said: 'Such ein Video zum Umtopfen einer Monstera', steps: ['Browser öffnen', 'Danach suchen', 'Erstes Video öffnen'], result: 'Es läuft jetzt.', ui: ['Browser', 'Monstera umtopfen', 'Monstera umtopfen, Schritt für Schritt', 'Pflege für Einsteiger', 'Wann umtopfen', 'Läuft'] },
      { chip: 'Termin buchen', said: 'Buche Physio am Donnerstag um 15:30', steps: ['Do 15:30 wählen', 'Name und Telefon eintragen', 'Vor dem Bezahlen fragen'], result: 'Anzahlung bezahlt. Termin bestätigt.', ui: ['Browser', 'Physiotherapie buchen', 'Do', 'Fr', 'Sa', 'Name', 'Mia Koch', 'Telefon', '030 000 1234', '10 € anzahlen', '10 € Anzahlung bezahlen?'] },
      { chip: 'In den Kalender', said: 'Trag den Physio-Termin am Donnerstag ein', steps: ['Kalender öffnen', 'Donnerstag anklicken', 'Titel und Zeit eingeben'], result: 'Termin eingetragen.', ui: ['Kalender', 'Dezember 2026', 'Mo', 'Di', 'Mi', 'Do', 'Fr', 'Physio 15:30', 'Teamrunde', 'Paket holen'] },
      { chip: 'Belege sortieren', said: 'Leg die Belege aus Downloads in einen Ordner', steps: ['„Spesen 2026“ anlegen', '3 Belege wählen', 'Hineinschieben'], result: '3 Belege abgelegt.', ui: ['Downloads', 'Spesen 2026', 'bahn.pdf', 'hotel.pdf', 'essen.jpg', 'urlaub.jpg', 'setup.dmg'] },
      { chip: 'Einstellung zeigen', said: 'Die Schrift ist zu klein. Wie wird sie größer?', steps: ['Links auf Anzeige klicken', 'Textgröße suchen', 'Regler nach rechts ziehen'], result: 'Eingekreist. Du ziehst.', ui: ['Einstellungen', 'Allgemein', 'Anzeige', 'Ton', 'Netzwerk', 'Textgröße', 'Klein', 'Groß', 'Das ist ein Beispieltext'] },
      { chip: 'Aufräumen', said: 'Lösche die alten Screenshots in Downloads', steps: ['Alte Screenshots finden', '8 auswählen', 'Vor dem Löschen fragen'], result: '8 Screenshots im Papierkorb.', ui: ['Downloads', 'Bildschirmfoto', '8 Screenshots löschen?'] },
    ],
  },
  ko: {
    title: '이렇게 말하면 됩니다',
    sub: '요청을 고르면 화면에서 어떻게 하는지 보입니다.',
    note: '브라우저에서 재생되는 데모입니다. 이름과 데이터는 가상이며 모델을 호출하지 않습니다.',
    replay: '다시 보기', idle: '한마디 하시면 해 드릴게요', listening: '듣는 중…', thinking: '생각 중…', step: '{n}단계',
    waiting: '확인 대기', allow: '이번만 허용', deny: '거부', denied: '취소했습니다. 바뀐 것은 없습니다.',
    scenes: [
      { chip: '메일 답장', said: '민지에게 화요일 10시 괜찮다고 답해 줘', steps: ['민지의 메일 열기', '답장 누르기', '답장 쓰기'], result: '초안을 만들었습니다. 보낼지는 직접 정하세요.', ui: ['메일', '받은편지함', '김민지', '화요일 괜찮아?', '화요일 10시에 올 수 있어?', '시립도서관', '예약한 책이 도착했어요', '답장', '화요일 10시 괜찮아. 그때 봐!', '보내기'] },
      { chip: '영상 찾기', said: '몬스테라 분갈이 영상 찾아 줘', steps: ['브라우저 열기', '검색하기', '첫 영상 열기'], result: '재생을 시작했습니다.', ui: ['브라우저', '몬스테라 분갈이', '몬스테라 분갈이 전 과정', '초보 관리법', '분갈이 시기', '재생 중'] },
      { chip: '예약하기', said: '목요일 3시 반 물리치료 예약해 줘', steps: ['목 15:30 선택', '이름과 전화 입력', '결제 전에 확인'], result: '예약금 결제, 예약 완료.', ui: ['브라우저', '물리치료 예약', '목', '금', '토', '이름', '이서준', '전화', '010-0000-1234', '예약금 ₩5,000 결제', '예약금 ₩5,000을 결제할까요?'] },
      { chip: '캘린더에 추가', said: '목요일 3시 반 치료를 캘린더에 넣어 줘', steps: ['캘린더 열기', '목요일 칸 누르기', '제목과 시간 입력'], result: '일정을 추가했습니다.', ui: ['캘린더', '2026년 12월', '월', '화', '수', '목', '금', '치료 15:30', '주간회의', '택배 수령'] },
      { chip: '영수증 정리', said: '다운로드의 영수증을 한 폴더에 모아 줘', steps: ['“2026 경비” 만들기', '영수증 3개 선택', '폴더로 이동'], result: '영수증 3개를 정리했습니다.', ui: ['다운로드', '2026 경비', '기차표.pdf', '숙박.pdf', '식사.jpg', '여행사진.jpg', '설치파일.dmg'] },
      { chip: '설정 위치 알려 줘', said: '글씨가 너무 작아. 어떻게 키워?', steps: ['왼쪽 디스플레이 누르기', '글자 크기 찾기', '슬라이더를 오른쪽으로'], result: '표시해 두었어요. 직접 끌어 보세요.', ui: ['시스템 설정', '일반', '디스플레이', '사운드', '네트워크', '글자 크기', '작게', '크게', '예시 문장입니다'] },
      { chip: '캡처 정리', said: '오래된 스크린샷 지워 줘', steps: ['오래된 파일 찾기', '8개 선택', '삭제 전에 확인'], result: '8개를 휴지통으로 옮겼습니다.', ui: ['다운로드', '스크린샷', '스크린샷 8개를 삭제할까요?'] },
    ],
  },
  es: {
    title: 'Puedes pedirlo así de simple',
    sub: 'Elige una petición y mira cómo se hace.',
    note: 'Demostración guionizada con nombres y datos inventados. No se llama a ningún modelo.',
    replay: 'Repetir', idle: 'Di algo y yo lo hago', listening: 'Escuchando…', thinking: 'Pensando…', step: 'Paso {n}',
    waiting: 'Esperando tu visto', allow: 'Permitir una vez', deny: 'Denegar', denied: 'Cancelado. No se cambió nada.',
    scenes: [
      { chip: 'Responder un correo', said: 'Dile a Lucía que el martes a las 10 me va bien', steps: ['Abrir el correo de Lucía', 'Pulsar Responder', 'Escribir la respuesta'], result: 'Borrador listo. Enviarlo es cosa tuya.', ui: ['Correo', 'Entrada', 'Lucía Ruiz', '¿Te va el martes?', '¿Puedes venir el martes a las 10?', 'Biblioteca', 'Tu reserva ya está', 'Responder', 'El martes a las 10 me va bien. ¡Nos vemos!', 'Enviar'] },
      { chip: 'Buscar un vídeo', said: 'Busca un vídeo para trasplantar una monstera', steps: ['Abrir el navegador', 'Buscarlo', 'Abrir el primer vídeo'], result: 'Ya se está reproduciendo.', ui: ['Navegador', 'trasplantar monstera', 'Trasplante de monstera paso a paso', 'Guía para principiantes', 'Cuándo trasplantar', 'Reproduciendo'] },
      { chip: 'Reservar cita', said: 'Reserva fisio el jueves a las 15:30', steps: ['Elegir jueves 15:30', 'Poner nombre y teléfono', 'Preguntar antes de pagar'], result: 'Señal pagada. Cita confirmada.', ui: ['Navegador', 'Reserva de fisioterapia', 'Jue', 'Vie', 'Sáb', 'Nombre', 'Marta Gil', 'Teléfono', '600 000 123', 'Pagar señal 10 €', '¿Pagar la señal de 10 €?'] },
      { chip: 'Apuntar en la agenda', said: 'Apunta el fisio del jueves en el calendario', steps: ['Abrir el calendario', 'Pulsar el jueves', 'Escribir título y hora'], result: 'Evento añadido.', ui: ['Calendario', 'Diciembre 2026', 'Lun', 'Mar', 'Mié', 'Jue', 'Vie', 'Fisio 15:30', 'Reunión', 'Recoger paquete'] },
      { chip: 'Ordenar recibos', said: 'Mete los recibos de Descargas en una carpeta', steps: ['Crear «Gastos 2026»', 'Elegir 3 recibos', 'Moverlos'], result: '3 recibos archivados.', ui: ['Descargas', 'Gastos 2026', 'tren.pdf', 'hotel.pdf', 'cena.jpg', 'viaje.jpg', 'setup.dmg'] },
      { chip: 'Enséñame un ajuste', said: 'La letra es muy pequeña. ¿Cómo la agrando?', steps: ['Pulsa Pantalla a la izquierda', 'Busca Tamaño del texto', 'Arrastra este control'], result: 'Te lo he rodeado. Arrástralo tú.', ui: ['Ajustes', 'General', 'Pantalla', 'Sonido', 'Red', 'Tamaño del texto', 'Pequeño', 'Grande', 'Esto es un texto de ejemplo'] },
      { chip: 'Limpiar capturas', said: 'Borra las capturas antiguas de Descargas', steps: ['Buscar capturas antiguas', 'Elegir 8', 'Preguntar antes de borrar'], result: '8 capturas a la papelera.', ui: ['Descargas', 'Captura', '¿Borrar 8 capturas?'] },
    ],
  },
  fr: {
    title: 'Vous pouvez simplement dire',
    sub: 'Choisissez une demande et regardez-la se réaliser.',
    note: 'Démonstration scénarisée, noms et données fictifs. Aucun modèle n’est appelé.',
    replay: 'Revoir', idle: 'Dites une phrase, je m’en charge', listening: 'J’écoute…', thinking: 'Je réfléchis…', step: 'Étape {n}',
    waiting: 'En attente de vous', allow: 'Autoriser une fois', deny: 'Refuser', denied: 'Annulé. Rien n’a été modifié.',
    scenes: [
      { chip: 'Répondre à un mail', said: 'Dis à Chloé que mardi à 10 h me va', steps: ['Ouvrir le mail de Chloé', 'Cliquer sur Répondre', 'Rédiger la réponse'], result: 'Brouillon prêt. À vous de l’envoyer.', ui: ['Mail', 'Réception', 'Chloé Martin', 'Mardi, ça va ?', 'Peux-tu venir mardi à 10 h ?', 'Médiathèque', 'Votre réservation est là', 'Répondre', 'Mardi à 10 h me va. À bientôt !', 'Envoyer'] },
      { chip: 'Trouver une vidéo', said: 'Trouve une vidéo pour rempoter un monstera', steps: ['Ouvrir le navigateur', 'Lancer la recherche', 'Ouvrir la première vidéo'], result: 'La lecture a commencé.', ui: ['Navigateur', 'rempoter monstera', 'Rempoter un monstera pas à pas', 'Guide pour débutants', 'Quand rempoter', 'En lecture'] },
      { chip: 'Prendre rendez-vous', said: 'Réserve la kiné jeudi à 15 h 30', steps: ['Choisir jeudi 15 h 30', 'Saisir nom et téléphone', 'Demander avant de payer'], result: 'Acompte payé. Rendez-vous confirmé.', ui: ['Navigateur', 'Réservation kiné', 'Jeu', 'Ven', 'Sam', 'Nom', 'Léa Petit', 'Téléphone', '06 00 00 12 34', 'Payer l’acompte 10 €', 'Payer l’acompte de 10 € ?'] },
      { chip: 'Noter à l’agenda', said: 'Mets la kiné de jeudi dans mon agenda', steps: ['Ouvrir l’agenda', 'Cliquer sur jeudi', 'Saisir titre et heure'], result: 'Événement ajouté.', ui: ['Agenda', 'Décembre 2026', 'Lun', 'Mar', 'Mer', 'Jeu', 'Ven', 'Kiné 15:30', 'Réunion', 'Colis à retirer'] },
      { chip: 'Classer les reçus', said: 'Range les reçus des Téléchargements dans un dossier', steps: ['Créer « Frais 2026 »', 'Choisir 3 reçus', 'Les déplacer'], result: '3 reçus classés.', ui: ['Téléchargements', 'Frais 2026', 'train.pdf', 'hotel.pdf', 'repas.jpg', 'voyage.jpg', 'setup.dmg'] },
      { chip: 'Montre-moi un réglage', said: 'Le texte est trop petit. Comment l’agrandir ?', steps: ['Cliquez sur Écran à gauche', 'Trouvez Taille du texte', 'Glissez ce curseur'], result: 'Je l’ai entouré. À vous de glisser.', ui: ['Réglages', 'Général', 'Écran', 'Son', 'Réseau', 'Taille du texte', 'Petit', 'Grand', 'Ceci est un exemple de texte'] },
      { chip: 'Faire le ménage', said: 'Supprime les vieilles captures des Téléchargements', steps: ['Trouver les captures', 'En choisir 8', 'Demander avant de supprimer'], result: '8 captures à la corbeille.', ui: ['Téléchargements', 'Capture', 'Supprimer 8 captures ?'] },
    ],
  },
};
