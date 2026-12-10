import { useForm } from "@tanstack/react-form"
import { useMutation } from "@tanstack/react-query"
import {
  Bot,
  ChevronRight,
  Info,
  KeyRound,
  Link,
  MessagesSquare,
  Plus,
  ShieldCheck,
  Trash2,
  Users,
} from "lucide-react"
import { useId, useState, type ReactElement } from "react"
import { z } from "zod"

import "@/api/client"
import {
  addZaloChannelPerson,
  deleteZaloChannel,
  putZaloChannel,
  removeZaloChannelPerson,
} from "@/api/generated/sdk.gen"
import { setZaloChannelGroupMutation } from "@/api/generated/@tanstack/react-query.gen"
import type {
  ZaloChannel,
  ZaloChannelGroup,
  ZaloChannelMode,
  ZaloChannelPerson,
  ZaloChannelSettings,
} from "@/api/generated/types.gen"
import { AvatarName } from "@/components/agent-avatar"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { ZaloIcon } from "@/components/icons/brand-icons"
import { TextField } from "@/components/text-field"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { useBotName, useMainBot } from "@/features/bots/use-bots"
import { said } from "@/lib/said"

import { botChoices, channelState, groupAsked, groupName, nameProblem } from "./channels-state"
import { useRefreshChannels, useZaloChannels } from "./use-channels"

// The Zalo Channels (issue #2267): each a bot of the Zalo Bot Platform, made in Zalo Bot Creator and set up by
// pasting its token, as a Lark Channel is set up by its app's secret (channels-screen.tsx), and never the owner's own
// Zalo: that one is the Zalo Integration. A card is laid out as a WhatsApp Channel's (whatsapp-channels.tsx) with the
// fields WhatsApp has: the Bot, who may talk, on or off, the link, people and groups. Zalo's Bot API lists no groups,
// so a group shows once someone names the bot there, and Zalo names a person by an id its app does not show, so
// the owner names himself by the id the bot tells him. The section does what `hypomnema channels zalo ...` does.

const zaloModeNames: Record<ZaloChannelMode, string> = {
  owner: "Only you",
  allowlist: "You and the people you add",
  everyone: "Everyone who writes to the bot",
}

// A Zalo user id, as the bot tells it: one word of letters, digits, dashes, underscores and dots
// (channelstore.ValidZaloID).
const zaloIDPattern = /^[A-Za-z0-9._-]{1,64}$/

function BotAvatarName({ id }: { id: string }) {
  return <AvatarName name={useBotName(id)} />
}

export function ZaloChannels({ bots, taken }: { bots: string[]; taken: string[] }) {
  const channels = useZaloChannels()
  const list = channels.data ?? []
  const names = [...taken, ...list.map((channel) => channel.name)]

  return (
    <section aria-labelledby="zalo-channels" className="flex flex-col gap-3">
      <div className="flex items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 id="zalo-channels" className="text-sm font-semibold text-foreground">
            Zalo
          </h2>
          <p className="text-xs text-muted-foreground">
            Each bot you make in Zalo Bot Creator is a door to one Bot. Your own Zalo stays under
            Integrations.
          </p>
        </div>
        {list.length > 0 && (
          <SetUpDialog
            bots={bots}
            taken={names}
            trigger={
              <Button variant="outline" size="sm">
                <Plus data-icon="inline-start" />
                Add a bot
              </Button>
            }
          />
        )}
      </div>
      <ErrorAlert error={channels.error} />
      {channels.isPending ? (
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <Spinner />
          Loading…
        </p>
      ) : list.length === 0 ? (
        !channels.error && <NoBotCard bots={bots} taken={names} />
      ) : (
        list.map((channel) => (
          <ZaloChannelCard key={channel.name} channel={channel} bots={bots} taken={names} />
        ))
      )}
    </section>
  )
}

function NoBotCard({ bots, taken }: { bots: string[]; taken: string[] }) {
  return (
    <Card size="sm" data-testid="zalo-channel-empty">
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-3">
            <ZaloIcon className="size-6 shrink-0" />
            <span className="flex flex-col gap-0.5">
              <span>Zalo</span>
              <CardDescription>A message to the bot is a message to a Bot</CardDescription>
            </span>
          </span>
        </CardTitle>
        <CardAction>
          <Badge variant="warning">Not set up</Badge>
        </CardAction>
      </CardHeader>
      <CardContent>
        <div className="flex flex-col gap-3 border-t pt-3 text-xs text-muted-foreground">
          <p>
            A channel is a bot of the Zalo Bot Platform. Make one in the Zalo app with Zalo Bot
            Creator, then give it a name here, paste its token and choose the Bot it talks to.
          </p>
          <span>
            <SetUpDialog
              bots={bots}
              taken={taken}
              trigger={
                <Button variant="outline" size="sm">
                  <Plus data-icon="inline-start" />
                  Add a bot
                </Button>
              }
            />
          </span>
        </div>
      </CardContent>
    </Card>
  )
}

function ZaloChannelCard({
  channel,
  bots,
  taken,
}: {
  channel: ZaloChannel
  bots: string[]
  taken: string[]
}) {
  const refresh = useRefreshChannels()
  const now = channelState(channel)
  const id = `zalo-${channel.name}`

  const change = useMutation({
    mutationFn: (body: ZaloChannelSettings) =>
      putZaloChannel({ path: { channel: channel.name }, body }),
    onSuccess: refresh,
  })

  return (
    <Card size="sm" data-testid="zalo-channel-card" aria-label={`Channel ${channel.name}`}>
      <CardHeader>
        <CardTitle>
          <span className="flex items-center gap-3">
            <ZaloIcon className="size-6 shrink-0" />
            <span className="flex min-w-0 flex-col gap-0.5">
              <span className="truncate">Zalo · {channel.name}</span>
              <CardDescription>
                bot <span className="font-mono">{channel.bot_id}</span> ·{" "}
                {channel.webhook ? "by webhook" : "by polling"}
              </CardDescription>
            </span>
          </span>
        </CardTitle>
        <CardAction wrap>
          <span className="flex flex-wrap items-center gap-1.5 sm:justify-end">
            <SetUpDialog
              channel={channel}
              bots={bots}
              taken={taken}
              trigger={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label="Change the token"
                  title="Change the token"
                >
                  <KeyRound />
                </Button>
              }
            />
            <ConfirmDialog
              trigger={
                <Button variant="ghost" size="icon-sm" aria-label="Remove" title="Remove">
                  <Trash2 />
                </Button>
              }
              title={`Remove the channel ${channel.name}?`}
              consequence="Hypomnema forgets the channel, its token, the people you added to it and its group chats, and takes its webhook off at Zalo. The bot stays in Zalo Bot Creator; the chats stay."
              action="Remove"
              done={`The channel ${channel.name} is removed`}
              run={() => deleteZaloChannel({ path: { channel: channel.name } })}
              onDone={refresh}
            />
            <span className="flex items-center gap-2 px-1 text-xs text-muted-foreground">
              <label htmlFor={`${id}-on`}>On</label>
              <Switch
                id={`${id}-on`}
                size="sm"
                checked={channel.enabled}
                disabled={change.isPending}
                onCheckedChange={(enabled) =>
                  change.mutate(
                    { enabled },
                    {
                      onSuccess: () =>
                        said(enabled ? `${channel.name} is on` : `${channel.name} is off`),
                    },
                  )
                }
              />
            </span>
            <Badge variant={now.good ? "success" : "warning"}>{now.label}</Badge>
          </span>
        </CardAction>
      </CardHeader>
      <CardContent>
        <div className="flex flex-col gap-3 border-t pt-3">
          <ErrorAlert error={change.error} />
          {channel.enabled && !channel.connected && (
            <output className="text-xs text-muted-foreground">
              {channel.last_error
                ? `It could not connect: ${channel.last_error}`
                : "It connects a moment after being switched on."}
            </output>
          )}
          {channel.connected_bot_id && (
            <output className="text-xs text-muted-foreground">
              Still connected as bot {channel.connected_bot_id}: the new token is used once the
              control plane starts again.
            </output>
          )}
          <div className="flex flex-wrap items-center gap-x-6 gap-y-2 text-xs text-muted-foreground">
            <span className="flex flex-wrap items-center gap-2">
              <label htmlFor={`${id}-bot`} title="Bot">
                <Bot className="size-4" aria-hidden />
                <span className="sr-only">Bot</span>
              </label>
              <Select
                value={channel.bot}
                disabled={change.isPending}
                onValueChange={(bot) => {
                  if (!bot) return

                  change.mutate(
                    { bot },
                    { onSuccess: () => said(`${channel.name} talks to another Bot`) },
                  )
                }}
              >
                <SelectTrigger id={`${id}-bot`} size="sm">
                  <SelectValue>{(value: string) => <BotAvatarName id={value} />}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {botChoices(bots, channel.bot).map((bot) => (
                    <SelectItem key={bot} value={bot}>
                      <BotAvatarName id={bot} />
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </span>
            <span className="flex flex-wrap items-center gap-2">
              <label
                htmlFor={`${id}-mode`}
                title="Who may talk to it. In a group you switch on, it applies to each member who asks the bot."
              >
                <ShieldCheck className="size-4" aria-hidden />
                <span className="sr-only">Who may talk to it</span>
              </label>
              <Select
                value={channel.mode}
                disabled={change.isPending}
                onValueChange={(mode) => mode && change.mutate({ mode })}
                items={zaloModeNames}
              >
                <SelectTrigger id={`${id}-mode`} size="sm">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(Object.keys(zaloModeNames) as ZaloChannelMode[]).map((mode) => (
                    <SelectItem key={mode} value={mode}>
                      {zaloModeNames[mode]}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </span>
            <span className="flex items-center gap-2">
              <label
                htmlFor={`${id}-web-link`}
                className="flex items-center gap-1.5"
                title="End a reply in a direct chat with a link to the chat here. A reply in a group never has one."
              >
                <Link className="size-4" aria-hidden />
                Link to Hypomnema
              </label>
              <Switch
                id={`${id}-web-link`}
                size="sm"
                checked={channel.web_link}
                disabled={change.isPending}
                onCheckedChange={(link) => change.mutate({ web_link: link })}
              />
            </span>
          </div>
          {channel.owner ? (
            <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <Info className="size-3.5 shrink-0" aria-hidden />
              Your messages are known by your Zalo user id {channel.owner}.
            </p>
          ) : (
            <OwnerForm channel={channel.name} />
          )}
          <GroupChats channel={channel} />
          <People channel={channel} />
        </div>
      </CardContent>
    </Card>
  )
}

const ownerSchema = z.object({
  owner: z
    .string()
    .trim()
    .refine((typed) => zaloIDPattern.test(typed), "The Zalo user id the bot told you."),
})

// OwnerForm names the owner of a Channel that has none yet: the bot answers nobody until then, and tells whoever
// writes to it their Zalo user id, as OpenClaw's Zalo tells one it pairs.
function OwnerForm({ channel }: { channel: string }) {
  const formId = useId()
  const refresh = useRefreshChannels()

  const save = useMutation({
    mutationFn: (owner: string) => putZaloChannel({ path: { channel }, body: { owner } }),
  })

  const form = useForm({
    defaultValues: { owner: "" },
    validators: { onSubmit: ownerSchema },
    onSubmit: async ({ value }) => {
      try {
        await save.mutateAsync(value.owner.trim())
      } catch {
        return // The form shows what the server refused.
      }

      await refresh()
      said("Your messages to the bot are known now")
    },
  })

  return (
    <form
      id={formId}
      aria-label="Your Zalo user id"
      autoComplete="off"
      noValidate
      className="flex flex-col gap-2 rounded-md border border-dashed p-3"
      onSubmit={(event) => {
        event.preventDefault()
        void form.handleSubmit()
      }}
    >
      <form.Field name="owner">
        {(field) => (
          <TextField
            field={field}
            label="Your Zalo user id"
            description="The bot answers nobody until you name yourself. Write to it from your own Zalo: it tells you your user id. Paste it here."
          />
        )}
      </form.Field>
      <ErrorAlert error={save.error} />
      <span>
        <Button type="submit" size="sm" disabled={save.isPending}>
          {save.isPending && <Spinner data-icon="inline-start" />}
          Save
        </Button>
      </span>
    </form>
  )
}

// GroupChats are the Zalo groups someone named the Channel's bot in: Zalo's Bot API lists none. A group is off until
// the owner switches it on (MemoryOS MEM-285); on, the bot answers a member who names or quotes it.
function GroupChats({ channel }: { channel: ZaloChannel }) {
  return (
    <section aria-label="Group chats" className="flex flex-col gap-2">
      <p className="flex items-center gap-1.5 text-xs font-medium text-foreground">
        <MessagesSquare className="size-3.5" aria-hidden />
        Group chats
      </p>
      {channel.groups.length === 0 ? (
        <output className="text-xs text-muted-foreground">
          No group chats yet. Add the bot to a Zalo group and name it there with @: the group shows
          here, off until you switch it on.
        </output>
      ) : (
        <ItemGroup>
          {channel.groups.map((group) => (
            <GroupRow key={group.chat_id} channel={channel.name} group={group} />
          ))}
        </ItemGroup>
      )}
    </section>
  )
}

function GroupRow({ channel, group }: { channel: string; group: ZaloChannelGroup }) {
  const refresh = useRefreshChannels()
  const shown = groupName(group)
  const id = `zlgroup-${channel}-${group.chat_id}`

  const change = useMutation({
    ...setZaloChannelGroupMutation(),
    onSuccess: async (_, { body: { enabled } }) => {
      await refresh()
      said(enabled ? `The bot answers in ${shown}` : `The bot no longer answers in ${shown}`)
    },
  })

  return (
    <Item variant="muted" size="sm" aria-label={`Group ${shown}`}>
      <ItemContent>
        <ItemTitle>{shown}</ItemTitle>
        <ItemDescription>
          {group.enabled ? `A mention or a quote · ${groupAsked(group)}` : groupAsked(group)}
        </ItemDescription>
        <span className="flex flex-wrap items-center gap-x-5 gap-y-2 pt-1 text-xs text-muted-foreground">
          <span className="flex items-center gap-2">
            <label htmlFor={`${id}-on`}>Answers here</label>
            <Switch
              id={`${id}-on`}
              size="sm"
              checked={group.enabled}
              disabled={change.isPending}
              onCheckedChange={(enabled) =>
                change.mutate({ path: { channel, group: group.chat_id }, body: { enabled } })
              }
            />
          </span>
        </span>
        {change.error && <ErrorAlert error={change.error} />}
      </ItemContent>
    </Item>
  )
}

function People({ channel }: { channel: ZaloChannel }) {
  const botName = useBotName(channel.bot)
  const refresh = useRefreshChannels()
  const count = channel.people.length

  return (
    <Sheet>
      <div className="flex min-w-0">
        <SheetTrigger
          render={
            <Button variant="ghost" size="sm" aria-label={`People you added to ${channel.name}`} />
          }
        >
          <Users data-icon="inline-start" />
          <span className="font-medium">People</span>
          <span className="min-w-0 truncate font-normal text-muted-foreground">
            {count === 0 ? "none" : `${count}`}
            {channel.mode !== "allowlist" && " · not used now"}
          </span>
          <ChevronRight data-icon="inline-end" />
        </SheetTrigger>
      </div>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{channel.name} · People you added</SheetTitle>
          <SheetDescription>
            They may talk to {botName} through this bot while you choose “{zaloModeNames.allowlist}
            ”: in a direct message, and in a group chat you switch on. The bot tells each person
            their Zalo user id when it does not take their message.
          </SheetDescription>
        </SheetHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-4 pb-6">
          <span>
            <AddPersonDialog
              channel={channel.name}
              trigger={
                <Button variant="outline" size="sm">
                  <Plus data-icon="inline-start" />
                  Add person
                </Button>
              }
            />
          </span>
          {count === 0 ? (
            <p className="text-xs text-muted-foreground">Nobody yet.</p>
          ) : (
            <ItemGroup>
              {channel.people.map((person) => (
                <PersonRow
                  key={person.user_id}
                  channel={channel.name}
                  person={person}
                  onDone={refresh}
                />
              ))}
            </ItemGroup>
          )}
        </div>
      </SheetContent>
    </Sheet>
  )
}

function PersonRow({
  channel,
  person,
  onDone,
}: {
  channel: string
  person: ZaloChannelPerson
  onDone: () => Promise<unknown>
}) {
  const shown = person.name || person.user_id

  return (
    <Item variant="muted" size="sm" aria-label={`Person ${shown}`}>
      <ItemContent>
        <ItemTitle>{shown}</ItemTitle>
        <ItemDescription>{person.user_id}</ItemDescription>
      </ItemContent>
      <ItemActions>
        <ConfirmDialog
          trigger={
            <Button variant="ghost" size="sm" aria-label={`Remove ${shown}`}>
              Remove
            </Button>
          }
          title={`Remove ${shown}?`}
          consequence="They can no longer give work through this bot while only the people you add may talk to it. Their chat stays."
          action="Remove"
          done={`${shown} is removed`}
          run={() => removeZaloChannelPerson({ path: { channel, person: person.user_id } })}
          onDone={onDone}
        />
      </ItemActions>
    </Item>
  )
}

const personSchema = z.object({
  who: z
    .string()
    .trim()
    .refine(
      (typed) => zaloIDPattern.test(typed),
      "Their Zalo user id, which the bot tells them when they write to it.",
    ),
})

function AddPersonDialog({ channel, trigger }: { channel: string; trigger: ReactElement }) {
  const formId = useId()
  const refresh = useRefreshChannels()
  const [open, setOpen] = useState(false)

  const add = useMutation({
    mutationFn: (who: string) =>
      addZaloChannelPerson({ path: { channel }, body: { who: who.trim() } }),
  })

  const form = useForm({
    defaultValues: { who: "" },
    validators: { onSubmit: personSchema },
    onSubmit: async ({ value }) => {
      try {
        await add.mutateAsync(value.who)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      form.reset()
      add.reset()
    }
  }

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>Add a person</DialogTitle>
          <DialogDescription>
            Their Zalo user id: the bot tells them when it does not take their message. A person is
            added to each channel apart.
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <form
            id={formId}
            autoComplete="off"
            noValidate
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              void form.handleSubmit()
            }}
          >
            <FieldGroup>
              <form.Field name="who">
                {(field) => <TextField field={field} label="Zalo user id" />}
              </form.Field>
            </FieldGroup>
            <ErrorAlert error={add.error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button
            type="submit"
            form={formId}
            focusableWhenDisabled={add.isPending}
            disabled={add.isPending}
          >
            {add.isPending && <Spinner data-icon="inline-start" />}
            Add
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const setUpSchema = z.object({ name: z.string(), token: z.string().trim(), bot: z.string() })

// SetUpDialog sets a Channel up with its bot's token, or changes the token of one: the token, typed into a password
// field, is checked by Zalo, goes to the vault and is never shown again.
function SetUpDialog({
  channel,
  bots,
  taken,
  trigger,
}: {
  channel?: ZaloChannel
  bots: string[]
  taken: string[]
  trigger: ReactElement
}) {
  const formId = useId()
  const main = useMainBot()
  const refresh = useRefreshChannels()
  const [open, setOpen] = useState(false)

  const save = useMutation({
    mutationFn: async (value: z.infer<typeof setUpSchema>) => {
      const name = channel?.name ?? value.name.trim()
      await putZaloChannel({
        path: { channel: name },
        body: channel ? { token: value.token } : { token: value.token, bot: value.bot },
      })

      return name
    },
  })

  const form = useForm({
    defaultValues: { name: channel || taken.length > 0 ? "" : "zalo", token: "", bot: main },
    validators: {
      onSubmit: setUpSchema.superRefine((value, ctx) => {
        if (!channel) {
          const wrong = nameProblem(value.name, taken)
          if (wrong) ctx.addIssue({ code: "custom", path: ["name"], message: wrong })
        }

        if (!value.token || /\s/.test(value.token)) {
          ctx.addIssue({
            code: "custom",
            path: ["token"],
            message: "The bot's token from Zalo Bot Creator, on one line.",
          })
        }
      }),
    },
    onSubmit: async ({ value }) => {
      let name: string
      try {
        name = await save.mutateAsync(value)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
      said(channel ? `${name} has its new token` : `${name} is set up`)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      form.reset()
      save.reset()
    }
  }

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {channel ? `Change the token of ${channel.name}` : "Add a Zalo bot"}
          </DialogTitle>
          <DialogDescription>
            {channel
              ? "Paste the bot's new token from Zalo Bot Creator. It is checked with Zalo and used once the control plane starts again."
              : "A bot of the Zalo Bot Platform, never your own Zalo: make it in the Zalo app with Zalo Bot Creator and paste its token. A new channel is on but answers nobody until you name yourself: write to the bot and it tells you your Zalo user id. Its groups are off until you switch each on."}
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <form
            id={formId}
            autoComplete="off"
            noValidate
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              void form.handleSubmit()
            }}
          >
            <FieldGroup>
              {!channel && (
                <form.Field name="name">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Name"
                      placeholder="zalo"
                      description="Lowercase letters, digits and dashes. It cannot be changed later."
                    />
                  )}
                </form.Field>
              )}
              <form.Field name="token">
                {(field) => (
                  <TextField
                    field={field}
                    label="Bot token"
                    secret
                    description="From Zalo Bot Creator. It goes to the vault and is never shown again."
                  />
                )}
              </form.Field>
              {!channel && (
                <form.Field name="bot">
                  {(field) => (
                    <Field>
                      <FieldLabel htmlFor={field.name}>Bot</FieldLabel>
                      <Select
                        name={field.name}
                        value={field.state.value}
                        onValueChange={(bot) => bot && field.handleChange(bot)}
                      >
                        <SelectTrigger id={field.name} width="full">
                          <SelectValue>
                            {(value: string) => <BotAvatarName id={value} />}
                          </SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          {botChoices(bots, main).map((bot) => (
                            <SelectItem key={bot} value={bot}>
                              <BotAvatarName id={bot} />
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <FieldDescription>The Bot a message to this bot talks to.</FieldDescription>
                    </Field>
                  )}
                </form.Field>
              )}
            </FieldGroup>
            <ErrorAlert error={save.error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button
            type="submit"
            form={formId}
            focusableWhenDisabled={save.isPending}
            disabled={save.isPending}
          >
            {save.isPending && <Spinner data-icon="inline-start" />}
            {channel ? "Save the token" : "Set up"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
