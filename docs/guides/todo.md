# Private tasks, reminders and morning briefings

Use natural language in the local CLI or in a Weixin or Feishu direct chat admitted by the channel. These entry points share the tasks and briefing settings of one `PICOCLAW_HOME`. Groups and synthetic conversations cannot use these tools.

## Everyday use

- “Add buying coffee beans to my todo list.” The item stays pending until completed or cancelled.
- “Remind me at 9 tomorrow morning to collect the parcel.” A reminder alone is archived after all configured destinations accept it.
- “Add the Friday report to my tasks and remind me on Thursday at 9.” Notification and completion are separate.
- “Remind me every Monday at 8 to water the plants.” A repeating reminder advances after sending. A repeating task advances when you complete the current occurrence.

Ask what is due, search by keyword, or refer to an item by number. For ambiguous changes, choose a numbered candidate. The assistant can propose a task from an incidental remark. Confirm it in the same session on the next turn within five minutes. Resetting the session with `/clear` or `/new` discards the choice and preserves saved items.

Requests are interpreted by the model. Check the dates and times in the receipt. A date-only deadline means the end of the local day. The time zone comes from the private preference or the process default. Recurrences can be daily, Monday through Friday, weekly, monthly or fixed intervals of at least one minute. The first occurrence determines the weekday or day of month. Months missing that day are skipped. Existing Cron jobs continue to run independently. Use Cron for scheduled automation requiring tools or reasoning.

## Set up private delivery

Add the following section to `config.json` and replace the example sender IDs.

```json
{
  "proactive": {
    "targets": [
      {"channel": "weixin", "sender_id": "YOUR_WEIXIN_ID"},
      {"channel": "feishu", "sender_id": "YOUR_FEISHU_OPEN_ID"}
    ],
    "briefing": {
      "enabled": true,
      "time": "07:30",
      "frequency": "daily",
      "city": "Chengdu",
      "news_topics": ["国内要闻", "国际要闻", "科技"],
      "news_limit": 5
    }
  }
}
```

1. Use the channel instance key from `channel_list` and the raw platform sender ID. Weixin uses `from_user_id` and Feishu typically uses `open_id`.
2. Limit private access using each channel's `allow_from`. An empty list or wildcard lets every direct sender on the platform access shared private data. Notification targets only specify delivery.
3. Start or reload Gateway. Send one direct message from each configured account so the service can learn the actual private chat addresses. Repeat after changing the channel account or Weixin login token.
4. Preview the morning briefing and try a short reminder. The preview is returned only to the requesting conversation. Without recipients you can manage tasks but push delivery is paused.

## Morning briefing

The initial schedule is daily at 07:30. The first database initialization reads the `briefing` defaults. Later changes are managed in chat. The recipient list continues to come from configuration. Native voice requests require a platform transcript or a working transcription service. Quotes, forwards and file attachments cannot authorize changes.

Try “晨报改到工作日早上八点”, “晨报天气看成都”, “晨报新闻多关注 AI、科技和游戏”, “暂停晨报一周” or “恢复晨报”. Use a morning time in 24-hour `HH:MM` notation. Frequency accepts `daily`, `weekdays`, `weekends` or a single weekday from `mon` through `sun`.

The digest includes today's tasks, overdue items and high-priority items for the next seven days. Open-Meteo receives the requested city and then its coordinates. Web Search receives the selected public topics with a one-day range request. Actual freshness depends on the provider. The model receives public news candidates for selection and summarization. The application attaches original HTTP(S) links. Up to five topics and five headlines are supported. Set the news limit to zero to disable news. If a source fails, the digest retains available sections.

## Delivery and recovery

Gateway checks on startup and every 30 seconds. Ordinary reminders can be sent without an available LLM. Overdue reminders catch up once. Morning briefings catch up before local noon. Each destination retries independently after 1, 5, 15 and 30 minutes. Ask about failed notifications and request a retry for a specific task. Channel acceptance does not establish that the recipient read the message. A crash between acceptance and the local commit can produce a duplicate.

The database is `$PICOCLAW_HOME/state/todo/todo.sqlite3`. The memory backup command covers the memory database only. Stop all clients sharing this home before copying or restoring the Todo directory outside the workspace. Restoring an older copy can replay notifications.
