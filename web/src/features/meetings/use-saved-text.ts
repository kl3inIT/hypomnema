import { useForm } from "@tanstack/react-form"

// useSavedText is the form of one text the server keeps; save answers it as kept. What is typed while it is being saved
// stays, not saved yet. The form lives as long as the component that calls this, whatever becomes of its field.
export function useSavedText(text: string, save: (text: string) => Promise<string>) {
  return useForm({
    defaultValues: { text },
    onSubmit: async ({ value, formApi }) => {
      const kept = await save(value.text)
      const typed = formApi.state.values.text
      formApi.reset({ text: kept })
      if (typed !== value.text) formApi.setFieldValue("text", typed)
    },
  })
}
