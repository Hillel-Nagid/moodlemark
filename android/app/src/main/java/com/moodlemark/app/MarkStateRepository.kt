package com.moodlemark.app

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

sealed class MarkUiState {
    data object Idle : MarkUiState()
    data class Marking(val link: String, val stepText: String) : MarkUiState()
    data class Finished(
        val result: MarkResult,
        val alert: MarkAlerts.Alert,
    ) : MarkUiState()
    data class Error(
        val alert: MarkAlerts.Alert,
        val unauthorized: Boolean = false,
    ) : MarkUiState()
}

/**
 * In-process live bridge between [MarkService] and [MainActivity] so the
 * on-screen UI updates in real time alongside the foreground notification.
 */
object MarkStateRepository {
    private val _state = MutableStateFlow<MarkUiState>(MarkUiState.Idle)
    val state: StateFlow<MarkUiState> = _state.asStateFlow()

    fun setMarking(link: String, stepText: String) {
        _state.value = MarkUiState.Marking(link, stepText)
    }

    fun setFinished(result: MarkResult, alert: MarkAlerts.Alert) {
        _state.value = MarkUiState.Finished(result, alert)
    }

    fun setError(alert: MarkAlerts.Alert, unauthorized: Boolean = false) {
        _state.value = MarkUiState.Error(alert, unauthorized)
    }

    fun clear() {
        _state.value = MarkUiState.Idle
    }
}
