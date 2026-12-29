package com.moodlemark.app

import android.content.res.ColorStateList
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import androidx.core.content.ContextCompat
import androidx.core.widget.ImageViewCompat
import androidx.recyclerview.widget.RecyclerView
import com.moodlemark.app.databinding.ItemHistoryBinding

class HistoryAdapter : RecyclerView.Adapter<HistoryAdapter.Holder>() {

    private var items: List<MarkResult> = emptyList()

    fun submitList(newItems: List<MarkResult>) {
        items = newItems
        notifyDataSetChanged()
    }

    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): Holder {
        val binding = ItemHistoryBinding.inflate(LayoutInflater.from(parent.context), parent, false)
        return Holder(binding)
    }

    override fun onBindViewHolder(holder: Holder, position: Int) {
        holder.bind(items[position], isLast = position == items.lastIndex)
    }

    override fun getItemCount(): Int = items.size

    class Holder(private val binding: ItemHistoryBinding) : RecyclerView.ViewHolder(binding.root) {
        fun bind(item: MarkResult, isLast: Boolean) {
            val ctx = binding.root.context
            val alert = MarkAlerts.fromResult(item)

            val (iconRes, tintColor) = when (alert.tone) {
                MarkAlerts.Tone.SUCCESS -> R.drawable.ic_check_circle to R.color.status_ok_fg
                MarkAlerts.Tone.WARNING -> R.drawable.ic_schedule to R.color.status_warn_fg
                MarkAlerts.Tone.ERROR -> R.drawable.ic_error_outline to R.color.status_err_fg
            }
            binding.historyStatusIcon.setImageResource(iconRes)
            ImageViewCompat.setImageTintList(
                binding.historyStatusIcon,
                ColorStateList.valueOf(ContextCompat.getColor(ctx, tintColor)),
            )

            binding.historyTitle.text = MarkAlerts.shortHistoryTitle(item)

            val parts = buildList {
                if (item.moodleName.isNotBlank()) add(item.moodleName)
                if (!item.triggeredBySelf && item.triggeredByEmail.isNotBlank()) {
                    add(ctx.getString(R.string.history_triggered_by, item.triggeredByEmail))
                }
                val dur = TimeFormat.formatDuration(item.durationMs)
                if (alert.isSuccess && dur.isNotBlank()) {
                    add(dur)
                } else if (!alert.isSuccess && item.detail.isNotBlank()) {
                    add(item.detail)
                }
            }
            binding.historySubtitle.text = parts.joinToString(" · ")
            binding.historySubtitle.visibility = if (parts.isEmpty()) View.GONE else View.VISIBLE

            binding.historyTime.text = TimeFormat.formatRelative(item.createdAt)
            binding.historyDivider.visibility = if (isLast) View.GONE else View.VISIBLE
        }
    }
}
